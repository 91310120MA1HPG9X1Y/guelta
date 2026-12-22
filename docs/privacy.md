# Privacy

This describes what the software does. It is not legal advice; operators must check the law where their players live.

**Collected:** a random player ID and session ID, event names and properties, timestamps, app version, language, time-zone offset, screen size, approximate device memory and network type. Country is stored only if the reverse proxy supplies it.

**Not collected:** IP addresses, user-agent strings, hardware or advertising IDs, precise location, contacts, or anything the player types. `gueltad` uses the IP address in memory for rate limiting and does not store it. The reverse proxy's own access log is the operator's responsibility.

**Player ID.** Generated on the device and kept in `localStorage`. It is not derived from the device and is lost when site data is cleared. Even random IDs may count as personal data in some jurisdictions.

**Consent.**

| State | Behaviour |
|---|---|
| `granted` | Normal operation |
| `pending` | Events stay in memory; nothing is stored or sent |
| `denied` | Nothing is collected; local data is erased, and other open tabs of the game stop too |

The operator chooses the initial state and obtains consent. Some laws, including Nigeria's 2025 GAID, require consent for non-essential tracking technologies similar to cookies.

**Retention.** Rejected events expire after 14 days. Events have no default expiry; operators should set one. Data for one player can be deleted by `uid`.
