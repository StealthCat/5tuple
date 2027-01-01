# Alerts in the read API

Connects the [alert inbox](../../features/alerts/README.md) to [local sign-in](../auth/README.md), the [summary history](../../services/summary/README.md) and a state file. Off unless you turn it on. Use synthetic data only.

It sends no notifications and never reads flow details. The dashboard shell does not link to the page yet.

## Turn it on

1. Write a rules file. Every `source_id` must be the API's `-source`.

   ```json
   {"version": 1, "rules": [
     {"id": "000000000000000000000000000000b1", "source_id": "00000000000000000000000000000001",
      "kind": "stall", "threshold": 180, "hold_seconds": 300, "severity": "critical", "enabled": true}
   ]}
   ```

   `id` is 32 lowercase hex digits. Keep it for the life of the rule. `kind` is `stall` (seconds without input), `decode` (share of datagrams, 0 to 1) or `volume` (multiple of the usual rate). Volume rules cannot judge summary history yet.

2. Create the state once, as the user that runs the API. Its directory must belong to that user or root, and nobody else may write to it. From `api/`:

   ```sh
   go run ./cmd/flowwatch-alerts init -state /path/to/alerts.json
   ```

3. Start `flowwatch-api` with `-alert-rules` and `-alert-state`. It refuses to start with only one of them or with an invalid rules file.

Without both flags the API has no alert routes and evaluates nothing.

## When evaluation is suspended

The API keeps running. The page and `GET /api/alerts` give the reason, and nothing can be changed. A state is never created, repaired or replaced by itself, because that would hide lost alerts.

| Reason | What to do |
| --- | --- |
| `state_missing` | Restore the file, or run `init` and accept that old alerts, snoozes and limits are gone. Then restart |
| `state_damaged` | The same, after moving the damaged file away |
| `state_incompatible` | Check the version, and that no rule ID got another source or kind |
| `state_unsafe` | The file needs mode 0600 and the right owner. Links are refused. See step 2 for the directory |
| `state_in_use` | Another API has the file open |
| `state_ahead` | The state is more than 5 minutes ahead of the clock. Correct the clock |
| `state_unwritable` | Check the disk. This one and the next end by themselves |
| `history_unavailable` | The history could not be read. That is not taken for silence |

## Behavior

- **Evaluation** runs every 15 seconds on whole minutes, one minute behind the clock. A window that arrives later than that may come too late to prevent a stall alert.
- **After downtime** it catches up from the saved position, up to 24 hours at a time. What the history no longer has is unknown, so it is neither silence nor recovery. Open alerts stay open.
- **The state file** is at most 16 MB and holds measurements, limits, opaque IDs and times. It holds no names, addresses or secrets. Evidence leaves it with the window it came from. Each save replaces the whole file. A power loss leaves the old or the new one.
- **Reads** use their own history handle, one at a time. Four previews may wait and more get 429, so alerts and the overview cannot use up each other's places.
- **A lock file** stays next to the state. Access rights are checked on Unix only.
- **Withdrawing data** from the history also takes the matching evidence out of the state at the next evaluation. To delete everything, stop the API and delete the state file.

## Checks

See the [inbox](../../features/alerts/README.md#checks).
