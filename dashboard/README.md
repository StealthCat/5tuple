# Offline pilot dashboard

`index.html` is the whole dashboard. Open it in a current browser, then choose or drop a JSON Lines file of [summary v1](../docs/summary-v1.md) rows. **Load synthetic demo** shows invented data under a permanent label.

There is no build, server or dependency. The browser reads the file in memory, and the page's content security policy blocks network requests.

**Theme** starts in Navy. Choose Oxblood for dark red, Light for a light background or System to follow the device between Light and Navy. The same control works with the keyboard. Only the theme choice is saved. Reloading never restores traffic or an imported filename.

When you open `index.html` directly, the browser can return an earlier theme or no saved choice on reload. The viewer uses the choice it receives and falls back to Navy if none is available. If storage is blocked, a change lasts for the current page only.

If you save output from Compose, use `--no-log-prefix`. Lines with a service-name prefix are not valid JSON. Keep live logs out of Git.

## Reading it

- **Times** are UTC. Preset ranges count back from the newest window in the file, not from now. A window that touches the range is counted whole, never prorated.
- **Zero and gaps** differ. A line on the baseline is a window that reported zero records. A hatched band is time with no usable window, so the value is unknown. Breaks shorter than one second are treated as timestamp rounding.
- **Inspect peak** selects the highest decoded rate. **First gap** selects the first missing interval in the visible range. From a selected window, **Previous gap** and **Next gap** go to the nearest missing interval in that direction. They stop at the ends so you never jump across the timeline by accident. The count follows the chart selection. Tap the plot or use arrows, Home, End and Escape. The dashed average divides total records by the duration of usable windows. The receipt strip shows one mark per usable window up to 100 windows. Short outlines mean no exporter datagrams. Miniature plots show rates per second for up to 2,000 windows. The full chart and table remain available for larger files.
- **Last receipt window** is the latest one with datagrams from the configured exporter. Datagrams from other sources do not count.
- **Stale** means the newest window ended more than three typical windows ago, with a two-minute minimum.

| Figure | Denominator |
|---|---|
| Records per second | the window's own `seconds` |
| IPv4, IPv6, VLAN, interface | `records` |
| Sampling | `records + options` |
| Invalid, missing template | `datagrams - rejected` |

With a zero denominator, the dashboard says "Not measurable" or leaves the percentage out.

| Line problem | Treatment |
|---|---|
| Unsupported schema, malformed JSON, missing fields, invalid values, truncated last line | left out and listed by line number |
| Exact duplicate | counted once |
| Overlapping windows, inconsistent counts | counted and flagged |

`octets` appears only in the window table, as a raw reported count. Large unsigned 64-bit values use the original JSON digits. Older browsers without JSON source access mark wide values unavailable and keep the other measurements. The minimum supported duration is one nanosecond, matching the collector.

## Tests

Use Node 24 and run these commands from `dashboard/`. CI also runs the summary contract in a separate required step.

```sh
npm test
node --test ../contracts/summary-v1/dashboard.test.cjs
npm run test:browser
```

The browser command needs Playwright and Chromium. For a local install in a POSIX shell, use a disposable directory as in CI.

```sh
tools=$(mktemp -d)
npm install --prefix "$tools" --ignore-scripts --no-audit --no-fund playwright@1.63.0
"$tools/node_modules/.bin/playwright" install chromium
export NODE_PATH="$tools/node_modules"
npm run test:browser
```

On Windows, set `$env:NODE_PATH` to the equivalent absolute `node_modules` path in PowerShell. Use the Playwright executable in its `.bin` directory to install Chromium.

| Component | Unit entry | Browser entry |
| --- | --- | --- |
| Viewer | tests/core.test.js | tests/browser.js |
| Shared UI | ui/tests/ui.test.js | ui/tests/browser.js |
| Onboarding | onboarding/tests/source.test.js | onboarding/tests/browser.js |
| Account | account/tests/session.test.js | account/tests/browser.js |
| Live account, and sign-in, activity and sign-out across the live shell | account/live/tests/session.test.js | account/live/tests/browser.js |
| Shell | shell/tests/view.test.js | shell/tests/browser.js |
| Table | Covered in browser | table/tests/browser.js |
| Charts | charts/tests/model.test.js | charts/tests/browser.js |
| Overview, read API client and live shell | pages/overview/tests/model.test.js | pages/overview/tests/browser.js |
| Collector health, and sign-out across the live pages | pages/health/tests/model.test.js | pages/health/tests/browser.js |
| Devices, alone and in the live shell | pages/devices/tests/model.test.js | pages/devices/tests/browser.js |
| Alerts, alone and in the live shell | features/alerts/tests/model.test.js | features/alerts/tests/browser.js |
| Networks, and its page in the live shell | features/networks/tests/model.test.js | features/networks/tests/browser.js |
| Conversations and its live navigation | features/conversations/tests/model.test.js | features/conversations/tests/browser.js |
| Protocols and its live navigation | features/protocols/tests/model.test.js | features/protocols/tests/browser.js |

Every test entry listed above is required. The runner prints each entry and stops on the first failure, including a missing component directory or test file.

The viewer checks the documented summary example with LF and CRLF and rejects absent, empty and malformed examples. All browser suites use offline Chromium contexts with synthetic files. Run the package commands instead of invoking individual browser scripts directly. The runner copies the dashboard to a fresh temporary directory, excludes old PNGs, requires each browser suite to load a local page and removes the copy even after failure. Viewer, UI, shell, table and chart scripts must produce fresh PNGs inside the copy. Onboarding and account must leave their screenshot directories untouched during ordinary runs. Existing chart SVG baselines remain inputs.

To intentionally refresh tracked PNGs after reviewing a visual change, run `npm run screenshots:update` with the same browser setup and inspect the Git diff. The runner enables `UPDATE_SCREENSHOTS=1` only for onboarding and supplies `--update` only to account. PNGs are copied back only after all suites pass. This command never updates SVG expectations.

## Screenshots

All use synthetic data.

| Palette | Desktop | Phone |
|---|---|---|
| Navy (default) | [Overview](screenshots/demo-desktop-dark.png) | [Overview](screenshots/demo-mobile-dark.png) |
| Oxblood | [Overview](screenshots/demo-desktop-oxblood.png) | [Overview](screenshots/demo-mobile-oxblood.png) |
| Light | [Overview](screenshots/demo-desktop-light.png) | [Overview](screenshots/demo-mobile-light.png) |

![Desktop demo in Navy with a zero interval and two hatched gaps](screenshots/demo-desktop-dark.png)

Also available are an [all-idle file](screenshots/all-idle-desktop.png) and an [unsupported schema](screenshots/unsupported-schema-mobile.png).
