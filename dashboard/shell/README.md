# 5Tuple navigation and time range

Open [index.html](index.html) directly from disk. This shell uses the [shared Current UI](../ui/README.md) and a local, deterministic aggregate demo. No build, API, credentials or internet connection are needed. Select **Synthetic demo** to check the source or open the [standalone file viewer](../index.html). The viewer remains independent of this application.

## Explore a spike

1. Select a preset under **Last hour**. Live follows the most recent completed minute. Pause to hold that end time. Resume moves the same duration to the latest minute.
2. Choose **Investigate peak** for up to five minutes around the busiest minute. Back restores the exact earlier interval, paused, and focuses the link. Forward revisits the investigation. The three navigation links keep the selected time and zone.
3. Choose **Custom range** to pause on an interval of one minute to 30 days. Both endpoints are whole minutes with an exclusive end. The end cannot be in the future. Changing time zone preserves the instants. Skipped or repeated daylight-saving minutes require an unambiguous time or UTC.
4. **Reset** returns to the live overview, last hour, UTC. It keeps your theme. Open **Appearance & shortcuts** in the header or navigation drawer to choose Navy (the default), Oxblood, Light or System. System follows the device between Light and Navy.

| Shortcut | Action |
| --- | --- |
| Alt + Shift + T | Open the time range dialog |
| Alt + Shift + P | Pause or resume |
| Alt + Shift + R | Reset the view |
| Escape | Dismiss a dialog or drawer and restore focus |

Shortcuts ignore text entry, form controls, composition, repeats and open dialogs. Navigation moves focus to the new page heading.

## Share a view

Copy the address after pausing for a fixed interval. For example, [this five-minute investigation](index.html#page=investigate&minutes=5&zone=UTC&end=29935545) uses a fixed UTC end. A link without an end follows the local clock. A file link needs the same local checkout path, or copy just its fragment onto another shell URL.

| Fragment field | Allowed values |
| --- | --- |
| `page` | `overview`, `investigate`, `collector` |
| `minutes` | 1–43,200 in decimal |
| `zone` | `UTC`, `Local` (recipient's browser zone), or an exact browser-supported time zone name |
| `end` | Optional UTC minutes since the Unix epoch. Fixed intervals stay within 2000–2099. |

The shell rebuilds the fragment from these fields and discards query parameters. Duplicate or unsupported fields fall back to safe defaults. It never constructs URLs from search text, tokens, source identifiers or form contents. Browser history holds only the safe view and a focus target. Only the shared theme choice persists in local storage.

## Demo boundaries

`view.js` handles time conversions and URL state. `shell.js` manages the dialogs, history, refresh and navigation. `demo.js` derives all previews from the same synthetic one-minute windows. The small preview averages contiguous minutes for long ranges. The peak and rankings use original per-minute rates. The collector strip summarizes up to 60 groups. The freshness badge describes the age of the **selected view**, which becomes stale more than three minutes after its end. It cannot diagnose a gateway outage.

The demo has complete coverage and no detailed records. It never reads a file, polls a service or enables retention. The previews exercise the shared time window while the dedicated chart, table and live pages are developed separately.

## Live page

[live.html](live.html) is the same shell around the [live overview](../pages/overview/README.md). It asks only the service it is served from, so it can't load data when opened from disk. The offline demo above still makes no requests.

- `live.js` provides the source: `start()` resolves once the service clock is known, `now()` replaces the browser clock, and `draw(view)` shows the page. Without it, `shell.js` uses the demo.
- It shows the overview, the [investigation](../pages/flows/), the [devices](../pages/devices/README.md), the [networks](../features/networks/README.md), [conversations](../features/conversations/README.md), [protocols](../features/protocols/README.md), the [alerts](../features/alerts/README.md) and the [collector page](../pages/health/README.md). `devices`, `networks`, `conversations`, `protocols` and `alerts` are page names only here, so the demo never offers them. They share one service clock and one private selection, `handoff`. Losing access on any of them clears all. Sign-in, sign-out in other tabs and session activity are described in the [account page](../account/live/README.md#in-the-live-shell).
- Its checks are part of the suites of those pages.

## Checks

Run from `dashboard/shell` with Node 24. The browser check uses Playwright with Chromium available to Node. Set `FW_BROWSER` to the path of an installed Chrome executable to use it instead.

```sh
node --test tests/view.test.js
node tests/browser.js
```

The browser test runs offline with a controlled clock. It checks focus, navigation, history, URL cleanup, pause/resume, invalid ranges, zone changes, input shortcuts, the link to the file viewer, layout down to 320 px and unexpected requests. It refreshes these screenshots.

| Width | Overview | Interaction |
| --- | --- | --- |
| 360 px | [Phone](screenshots/360.png) | [Drawer](screenshots/drawer-360.png) |
| 768 px | [Tablet](screenshots/768.png) | [Custom time range](screenshots/range-768.png) |
| 1440 px | [Desktop](screenshots/1440.png) | [Investigation](screenshots/investigate-1440.png) |
