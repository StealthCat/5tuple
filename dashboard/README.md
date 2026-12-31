# Offline pilot dashboard

`index.html` is the whole dashboard. Open it in a current browser, then choose or drop a JSON Lines file of [summary v1](../docs/summary-v1.md) rows. **Load synthetic demo** shows invented data under a permanent label.

There is no build, server, dependency or stored state. The file is read in the browser, and the page's content security policy blocks network requests.

If you save output from Compose, use `--no-log-prefix`. Lines with a service-name prefix are not valid JSON. Keep live logs out of Git.

## Reading it

- **Times** are UTC. Preset ranges count back from the newest window in the file, not from now. A window that touches the range is counted whole, never prorated.
- **Zero and gaps** differ. A line on the baseline is a window that reported zero records. A gray band is time with no usable window, so the value is unknown. Breaks shorter than one second are treated as timestamp rounding.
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

From `dashboard/`, with Node 20 or later:

```bash
npm test
```

This checks the parser and calculations using the script inside `index.html`. It covers the all-idle, truncated, fractional and unsupported-schema files in `tests/fixtures/`.

With Playwright and Chromium available to Node, this drives the page over `file://` and rewrites `screenshots/`:

```bash
npm run test:browser
```

## Screenshots

All use synthetic data.

| Desktop | Mobile |
|---|---|
| ![Desktop demo, light theme](screenshots/demo-desktop-light.png) | ![Mobile demo, dark theme](screenshots/demo-mobile-dark.png) |

Also in `screenshots/`: the demo in the opposite themes, an all-idle file and an unsupported schema.
