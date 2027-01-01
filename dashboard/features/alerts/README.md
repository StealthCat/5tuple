# Alert inbox

Shows what set off an alert, lets an administrator triage it, and opens the matching period in the charts.

| Evidence | Phone | Trying limits |
| --- | --- | --- |
| ![Alert list with evidence](screenshots/desktop-light.png) | ![Evidence on a phone](screenshots/phone-evidence.png) | ![Preview of new limits](screenshots/preview-limits.png) |

`screenshots/` also has dark, forced-color and phone list views.

## Open it

- **[preview.html](preview.html)** opens from disk with synthetic data. Add `?role=viewer` to see what a viewer sees.
- **live.html** uses the [alert service](../../../features/alerts/README.md). The read API serves its routes [when alerts are on](../../../api/alerts/README.md). Nothing serves the page itself yet, and the shell does not link to it.

## What it does

- **Filters:** state, severity and source, plus the time range from the address. An alert counts when any part of it falls in the range. The page says how many open alerts lie outside it.
- **Empty list:** says whether any rule could judge. No alerts is not shown as good news when nothing was checked.
- **Suspended:** if the service cannot judge its rules, the page says so and why, and never calls that healthy.
- **Evidence:** the measurement that opened the alert, its limit, and a timeline.
- **Link to the charts:** covers the alert and five minutes on each side. It keeps the time zone. Filters and the selected alert stay in memory, so Back restores them inside the shell. Opening another page, as `live.html` does today, can lose them.
- **Keyboard:** Up and Down move through the list, Enter opens an alert, Escape returns to it.
- **Viewers** see the evidence but no controls. The service decides; the page only hides what would be refused.
- **Sign-out** removes everything, including filters. A late answer restores nothing.

The address holds only the page, range and time zone. Nothing is stored in the browser.

## Add it to the shell

1. Add `alerts: 'Alerts'` to `pages` in `shell/view.js`, and a link to the navigation.
2. Call `draw(view, end)` when the range changes, `refresh()` to load, `tick()` every second and `leave()` on another page. See `live.js`.
3. Use the service's time as the clock. Snoozes end by it.
4. In `pivot(view, context)`, go to `view`. `context.source_id` names the source. Keep it out of the address.

## Checks

From `dashboard`, with Node 24 and Playwright:

```sh
node --test features/alerts/tests/model.test.js
node --require ./tests/offline.js features/alerts/tests/browser.js
```

The browser run checks text contrast for the list, an open alert and every dialog in Light, Navy, Oxblood and System. Disabled controls are left out.

Add `--update` to the second command to write the screenshots again. `tests/live.js` is started by the [service's tests](../../../features/alerts/README.md#checks). Those also keep `tests/fixtures.js` equal to what the real service returns.
