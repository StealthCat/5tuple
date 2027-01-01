# Alerts in the read API

Connects the [alert inbox](../../features/alerts/README.md) to [local sign-in](../auth/README.md), the [summary history](../../services/summary/README.md) and a state file. Off unless you turn it on. Use synthetic data only.

It sends no notifications and never reads flow details. The [Alerts page](../../dashboard/features/alerts/README.md) of the live dashboard shows them, and says so when they are off.

**Supported on Linux only**, where CI runs it. On other Unix systems the same checks are built in but untested. On Windows neither access rights nor links are checked, and a rename is not confirmed by the disk, so use it there for development only.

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

The API keeps running. The page and `GET /api/alerts` give the reason, and nothing can be changed. A state is never created, repaired or replaced by itself, because that would hide lost alerts. This also holds while the API runs: it checks the file before every save, and a lost, replaced or exposed file stops evaluation until a restart. Evidence in the file does not expire while evaluation is suspended, so delete the file if that lasts.

| Reason | What to do |
| --- | --- |
| `state_missing` | Restore the file, or run `init` and accept that old alerts, snoozes and limits are gone. Then restart |
| `state_damaged` | The same, after moving the damaged file away |
| `state_incompatible` | Check the version, and that no rule ID got another source or kind |
| `state_unsafe` | The file needs mode 0600 and the right owner. Links are refused. See step 2 for the directory |
| `state_in_use` | Another API has the file open |
| `state_ahead` | The state is more than 5 minutes ahead of the clock. Correct the clock |
| `state_replaced` | Someone replaced or edited the file while the API was using it. It is left as it is. Put the right file in place, then restart |
| `state_unconfirmed` | The last save is in the file, but the disk did not confirm it. Check the disk, then restart. The API continues from what the file holds |
| `state_unwritable` | Nothing was saved or changed. Check the disk. This one and the next end by themselves |
| `history_unavailable` | The history could not be read. That is not taken for silence |

## Behavior

- **Evaluation** runs every 15 seconds on whole minutes, one minute behind the clock. A window that arrives later than that may come too late to prevent a stall alert.
- **After downtime** it catches up from the saved position, up to 24 hours at a time. What the history no longer has is unknown, so it is neither silence nor recovery. After more than 5 minutes of downtime, this also holds for an empty history. Open alerts stay open.
- **The state file** is at most 16 MB and holds measurements, limits, opaque IDs and times. It holds no names, addresses or secrets. Evidence leaves it with the window it came from. Each save replaces the whole file. A power loss leaves the old or the new one.
- **Reads** use their own history handle, one at a time. Four previews may wait and more get 429, so alerts and the overview cannot use up each other's places.
- **Two more names are reserved** next to the state: `PATH.lock`, which stays, and `PATH.staging`, which exists during a save. A leftover from a crash is removed at the next start. No other file is touched.
- **Changing the file by hand** is safe only while the API is stopped. A change in the instant between the last check and the save cannot be seen. Only the same user or root could make it.
- **Withdrawing data** from the history, in part or completely, also takes the matching measurements out of alerts and out of the evaluators, within about a minute. Alerts stay open and keep their times, because missing data is no recovery. A history that cannot be read withdraws nothing. If the state cannot be saved, the page still loses them at once, and the file with the next save that works. To delete everything, stop the API and delete the state file.

## Checks

See the [inbox](../../features/alerts/README.md#checks).
