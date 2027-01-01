# Alert triage service

Go package behind the [alert inbox](../../dashboard/features/alerts/README.md). It runs the [#39 rules](../../services/alerts/README.md), keeps their incidents, and lets administrators acknowledge, snooze, pause and change limits. It sends nothing and starts nothing by itself.

The read API registers it when an operator turns it on. See [alerts in the API](../../api/alerts/README.md). The dashboard shell does not link to the page yet.

## Connect it

```go
triage, err := inbox.New(inbox.Config{
	Access: access, Log: auditLogger, Rules: rules, History: history, Retention: retention, Timeout: 5 * time.Second,
	State: saved, Save: save, // leave both out to keep the state in memory
})
triage.Register(mux)     // the sign-in service must wrap the mux
err = triage.Advance(in) // new windows, oldest first, and the time up to which all input has arrived
```

- `Advance` evaluates minute by minute and saves the result together with its position, or changes nothing.
- Time before `Input.Unknown` is skipped. It opens and closes nothing. Never pass a zero window for missing time.
- A rule judges nothing until its `Enabled` is set. There can be 16 rules.
- This package does not import the API. [`api/alerts`](../../api/alerts) holds the adapters for the sign-in service, the summary history and the state file. [`scene`](scene) is synthetic data for both test suites.

## Routes

| Route | Permission | Body |
| --- | --- | --- |
| `GET /api/alerts` | `read_summary` | |
| `POST /api/alerts/actions` | `manage_accounts` | `id`, `revision`, `action` (`acknowledge`, `snooze`, `unsnooze`), and `until_utc` for a snooze |
| `POST /api/alerts/maintenance` | `manage_accounts` | `source_id`, `revision` (the `maintenance_revision` of its rules), `until_utc` (`null` ends it) |
| `POST /api/alerts/preview` | `manage_accounts` | `rule_id`, `threshold`, `hold_seconds`. Changes nothing |
| `POST /api/alerts/rules` | `manage_accounts` | the same, plus `revision` |

The list says whether the rules are being judged: `evaluation.state` is `running` or `suspended`, and `reason` is one of the [fixed reasons](../../api/alerts/README.md#when-evaluation-is-suspended).

Bodies are JSON, at most 4 KB. Errors are `{"error":"code"}` and never repeat input.

| Status | Code | Meaning |
| --- | --- | --- |
| 400 | `invalid_request` | Nothing changed |
| 401, 403 | `sign_in_required`, `forbidden` | The same answer whether or not the alert exists |
| 409 | `changed` | The revision is outdated, or the alert or maintenance has ended. Nothing changed |
| 409 | `maintenance` | The evaluator takes no acknowledgment during maintenance |
| 429 | `too_many_requests` | Too many previews wait already. Try again after `Retry-After` |
| 503, 504 | `unavailable`, `timeout` | The accounts or past data could not be read, evaluation is suspended, or the change could not be saved and was undone |

## Behavior to know about

- **Permission** is checked before the body is read, and again right before a change applies, the list is built, past windows are read or a preview is returned. Only a clear `forbidden` gives the viewer's list. A lost session is 401 and unreadable accounts are 503.
- **Revisions** make sure an action applies only to what the person saw. They are saved too. A new state starts them at the clock, so a page from before does not match by accident.
- **Acknowledging** uses the evaluator's own time. Wall time would make it drop the next window and delay the recovery.
- **Snoozing** never touches the evaluator. It ends on the server clock, after at most 24 hours, or when the alert closes.
- **Maintenance** covers every rule of a source, for at most 24 hours. Open alerts stay open.
- **New limits** start a new evaluator. An open alert closes with the reason `limits changed`, which is not a recovery.
- **Previews** run the real evaluator over the last 24 hours. They do not know about past maintenance. `insufficient` and `unavailable` mean that nothing could be judged.
- **Volume rules** cannot judge windows from the summary history, because it cannot prove that sampling stayed the same.
- **Evidence** is deleted with the oldest window it came from.
- **Severity** is `warning` unless a rule is configured as `critical`. Notifications (#41) always send `warning`.
- **Audit events** hold the time, an opaque actor and target, the action, the result and a fixed reason. They never hold names, limits or input. The operator must delete them within 7 days.
- **Saved state** holds incidents, snoozes, maintenance, changed limits, evaluators and the position. A change counts only once it is saved. If the state is lost or a save is in doubt, nothing changes until a restart. Deadlines are absolute, so downtime does not move them.
- **Changed configuration** is compared with the saved state at the start:

  | Change | Result |
  | --- | --- |
  | Limits, and nobody set others in the inbox | The new limits apply. An open alert closes as `limits changed` |
  | Limits, but others were set in the inbox | The rule stops with `limits need confirmation` until an administrator chooses under "Try limits" |
  | Rule turned off | Its open alert closes as `rule turned off` |
  | Rule removed | Its saved alerts are dropped |
  | Same ID, other source or kind | The state no longer fits and evaluation is suspended. Use a new ID |
- **At most 200 closed and open alerts** are kept per rule. The oldest go first.

## Checks

With Go 1.26 or later:

```sh
go vet ./features/alerts/... && go test -race -count=1 ./features/alerts/...
cd api && go vet ./... && go test -race -count=1 ./alerts ./cmd/...
ALERTS_BROWSER=1 go test -count=1 -run LivePage -v ./alerts
```

Run them from the repository root. The first line uses a stand-in for sign-in. The second uses the real sign-in service, history and API command with made-up accounts. The last one also needs Node and Playwright, and opens the page in Chromium against the service on loopback TLS. Windows are synthetic and the clock is simulated.
