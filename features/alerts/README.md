# Alert triage service

Go package behind the [alert inbox](../../dashboard/features/alerts/README.md). It runs the [#39 rules](../../services/alerts/README.md), keeps their incidents, and lets administrators acknowledge, snooze, pause and change limits. It sends nothing and starts nothing by itself.

**Not connected yet.** No command registers these routes or feeds them data. The read API stays read-only.

## Connect it

```go
triage, err := inbox.New(inbox.Config{
	Access: session.Access{Auth: service}, Log: auditLogger, Rules: rules,
	History: session.FromSummary(store), Retention: retention, Timeout: 5 * time.Second,
})
triage.Register(mux)            // service.Protect must wrap the mux
triage.Observe(source, window)  // oldest first
triage.Tick(watermark)          // once all input up to that time has been observed
```

- Without `Tick`, no stall is ever found. Never pass a zero window for missing time.
- A rule judges nothing until its `Enabled` is set.
- This package does not import the API. [`session`](session/session.go) holds the adapters for the sign-in service and the summary history. It is a separate module, so the adapters can move into the API when that registers the routes.

## Routes

| Route | Permission | Body |
| --- | --- | --- |
| `GET /api/alerts` | `read_summary` | |
| `POST /api/alerts/actions` | `manage_accounts` | `id`, `revision`, `action` (`acknowledge`, `snooze`, `unsnooze`), and `until_utc` for a snooze |
| `POST /api/alerts/maintenance` | `manage_accounts` | `source_id`, `revision` (the `maintenance_revision` of its rules), `until_utc` (`null` ends it) |
| `POST /api/alerts/preview` | `manage_accounts` | `rule_id`, `threshold`, `hold_seconds`. Changes nothing |
| `POST /api/alerts/rules` | `manage_accounts` | the same, plus `revision` |

Bodies are JSON, at most 4 KB. Errors are `{"error":"code"}` and never repeat input.

| Status | Code | Meaning |
| --- | --- | --- |
| 400 | `invalid_request` | Nothing changed |
| 401, 403 | `sign_in_required`, `forbidden` | The same answer whether or not the alert exists |
| 409 | `changed` | The revision is outdated, or the alert or maintenance has ended. Nothing changed |
| 409 | `maintenance` | The evaluator takes no acknowledgment during maintenance |
| 503, 504 | `unavailable`, `timeout` | The accounts or past data could not be read |

## Behavior to know about

- **Permission** is checked before the body is read, and again right before a change applies, the list is built, past windows are read or a preview is returned. Only a clear `forbidden` gives the viewer's list. A lost session is 401 and unreadable accounts are 503.
- **Revisions** make sure an action applies only to what the person saw. They start at the clock, so a page from before a restart does not match by accident.
- **Acknowledging** uses the evaluator's own time. Wall time would make it drop the next window and delay the recovery.
- **Snoozing** never touches the evaluator. It ends on the server clock, after at most 24 hours, or when the alert closes.
- **Maintenance** covers every rule of a source, for at most 24 hours. Open alerts stay open.
- **New limits** start a new evaluator. An open alert closes with the reason `limits changed`, which is not a recovery.
- **Previews** run the real evaluator over the last 24 hours. They do not know about past maintenance. `insufficient` and `unavailable` mean that nothing could be judged.
- **Volume rules** cannot judge windows from the summary history, because it cannot prove that sampling stayed the same.
- **Evidence** is deleted with the oldest window it came from.
- **Severity** is `warning` unless a rule is configured as `critical`. Notifications (#41) always send `warning`.
- **Audit events** hold the time, an opaque actor and target, the action, the result and a fixed reason. They never hold names, limits or input. The operator must delete them within 7 days.
- **State is in memory.** A restart loses incidents, snoozes, maintenance and changed limits.

## Checks

With Go 1.26 or later:

```sh
cd features/alerts && go vet ./... && go test -race -count=1 ./...
cd session && go vet ./... && go test -race -count=1 ./...
ALERTS_BROWSER=1 go test -count=1 -run LivePage -v ./...
```

The first line uses a stand-in for sign-in. The second uses the real sign-in service with made-up accounts. The last one also needs Node and Playwright, and opens the page in Chromium against the service on loopback TLS. Windows are synthetic and the clock is simulated.
