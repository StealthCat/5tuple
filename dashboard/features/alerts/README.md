# Alert inbox

Shows what set off an alert, lets an administrator triage it, and opens the matching period in the charts.

| In the live shell | Phone | Trying limits |
| --- | --- | --- |
| ![Alert list with evidence in the live shell](screenshots/shell-desktop.png) | ![Alerts on a phone](screenshots/shell-phone.png) | ![Preview of new limits](screenshots/preview-limits.png) |

`screenshots/` also has dark, forced-color and phone evidence views, and the page when [alerts are off](screenshots/shell-off.png).

## Open it

- **[preview.html](preview.html)** opens from disk with synthetic data. Add `?role=viewer` to see what a viewer sees.
- **Alerts** in the [live shell](../../shell/README.md#live-page) uses the [alert service](../../../features/alerts/README.md). The read API serves its routes only [when an operator turns alerts on](../../../api/alerts/README.md). Otherwise the page says that alerts are off.

## What it does

- **Filters:** state, severity and source, plus the time range from the address. An alert counts when any part of it falls in the range. The page says how many open alerts lie outside it.
- **Empty list:** says whether any rule could judge. No alerts is not shown as good news when nothing was checked.
- **Suspended:** if the service cannot judge its rules, the page says so and why, and never calls that healthy.
- **Evidence:** the measurement that opened the alert, its limit, and a timeline.
- **Link to the charts:** covers the alert and five minutes on each side. It keeps the time zone and any address filter, and passes the source in memory. Back restores the filters and the selected alert.
- **Keyboard:** Up and Down move through the list, Enter opens an alert, Escape returns to it.
- **Viewers** see the evidence but no controls. The service decides; the page only hides what would be refused.
- **Trying limits** sends one preview at a time, because the service refuses a second. The newest choice waits for its turn.
- **Losing access** on any live page removes everything, including filters and open dialogs. A late answer restores nothing.
- **Leaving the page** removes the alerts from it and keeps only the filters and the selection. An action already sent is still applied, and the page shows the result when it is opened again.
- **Refresh:** on opening, and every minute while the range is live. A hidden tab waits until it is shown. None of this extends the session.

The address holds only the page, range and time zone. Nothing is stored in the browser.

## In the shell

`shell/live.js` owns the session, the service clock and navigation. It calls `draw(view, end)` when the range changes, `refresh()` to load, `tick()` every second and `leave()` on another page. The page empties itself when `handoff` clears. `pivot(view, context)` opens the charts. `context.source_id` must stay out of the address.

## Checks

From `dashboard`, with Node 24 and Playwright:

```sh
node --test features/alerts/tests/model.test.js
node --require ./tests/offline.js features/alerts/tests/browser.js
```

The browser run checks text contrast for the list, an open alert and every dialog in Light, Navy, Oxblood and System. Disabled controls are left out. `tests/shell.js` is part of that run and opens the real live shell with a made-up service: navigation, sign-out during every kind of request, alerts that are off, keyboard use and widths from 320 px.

Add `--update` to the second command to write the screenshots again. `tests/live.js` signs in through the account page and uses the shell against the real alert service. It is started by the [service's tests](../../../features/alerts/README.md#checks). Those also keep `tests/fixtures.js` equal to what the real service returns.
