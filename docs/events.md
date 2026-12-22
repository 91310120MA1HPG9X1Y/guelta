# Event catalogue

Any valid event name is accepted. These names have agreed meanings, and the bundled dashboards rely on them.

## Sent by the SDK

| Event | When | Properties |
|---|---|---|
| `session_start` | Page load, or return after 30 min hidden | `first` (new player) |
| `session_ping` | Built into a batch when play time has advanced since the last event | |

Session length is the highest `active_ms` in the session. There is no session-end event because mobile browsers cannot send one reliably.

## Sent by the game

| Event | When | Properties |
|---|---|---|
| `game_ready` | First playable screen | `load_ms` |
| `level_start` | A level begins | `level`, `attempt` |
| `level_clear` | Level won | `level`, `attempt`, `seconds` |
| `level_fail` | Level lost | `level`, `attempt`, `seconds`, `reason` |
| `level_quit` | Level abandoned from the menu | `level`, `attempt`, `seconds` |
| `level_retry` | Player taps retry | `level`, `attempt` |
| `ad_prompt_shown` | A rewarded-ad offer appears | `placement`, `level` |
| `ad_prompt_declined` | Player closes or skips the offer | `placement`, `level` |
| `ad_clicked` | Player accepts the offer | `placement`, `level` |
| `ad_completed` | Ad finished and reward granted | `placement`, `level` |
| `ad_not_completed` | No reward granted | `placement`, `level`, `reason` if known |

`level_clear`, `level_fail`, `level_quit`, `ad_completed` and `ad_not_completed` are critical: they are written to storage at once.

Some ad SDKs report "closed early" and "no ad available" identically. Omit `reason` in that case; do not guess.

## Rules

- `snake_case`; put variable data in properties, never in the name (`level_start` with `level: 3`, not `level_3_start`).
- Keep one type per property. `level` is always a number.
- Keep text values to a small fixed set. No free text, no personal data.
- `seconds` is visible time spent in the level.
- `attempt` starts at 1 and increases with each start of the same level.

## Questions these answer

| Question | Events |
|---|---|
| Where do players stop? | `level_start` to `level_clear`, by `level` |
| Which levels are too hard? | `level_fail` / `level_start`, by `level` |
| Do players accept ads after failing? | `ad_prompt_shown` to `ad_clicked` to `ad_completed`, by `level` |
| Do players return? | `session_start` by `uid`, excluding `ephemeral` |
| How long do they play? | highest `active_ms` per `sid` |
