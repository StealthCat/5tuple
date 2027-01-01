# Traffic charts

A time-series chart for summary files and live queries, built on the [shared components](../ui/README.md). Open [demo.html](demo.html) from disk. There is no build, dependency or network use, and all demo data is synthetic.

| Light | Dark |
|---|---|
| ![Charts, light theme](screenshots/desktop-light.png) | ![Charts, dark theme](screenshots/desktop-dark.png) |

Also: [phone, light](screenshots/phone-light.png), [phone, dark](screenshots/phone-dark.png), [forced colors](screenshots/forced-colors.png).

## Use it

Load `ui/tokens.css`, `ui/components.css`, `ui/ui.js`, then `chart.css`, `model.js` and `chart.js`. It works with `script-src 'self'; style-src 'self'`.

```js
const chart = FlowChart.create(element, {
  title: 'Decoded records, 24 hours',
  rows: FlowChart.fromSummary(parsed.rows, 'records'),
  from, to,                                     // ms; unknown time at either end is drawn as missing
  prior: { name: 'Prior day', rows, shift: 86400000 },
  onrange: (range) => {}                        // {from, to}, or null after a reset
});
chart.update({ rows, from, to });               // keeps the zoom, and a selection in progress, while in range
chart.zoom({ from, to });                       // null resets
chart.range(); chart.destroy();
```

| Option | Meaning |
|---|---|
| `measure` | `records` (default) or `datagrams`. Must match the measure given to the row function. |
| `name` | name of the main line in the legend |
| `missing` | `[{start, end}]` holes the source reports inside a row it still returned |

`fromSummary` takes the rows of the offline viewer's parser. `fromQuery` takes window rows of the read API **as drafted** in #18, one source at a time. Check it again when that contract merges.

Rows with a `windows` count above 1 are averages already, as the read API returns for `bucket_seconds`. `fromQuery` passes that count on. The length of a row is not used for this, because a collector may use long windows.

## What the drawing means

- **A line never crosses missing time.** Points are cut at every gap of one second or more. Even a gap thinner than a pixel is drawn 5 px wide, hatched, with a mark on the baseline. A window that covers a second or more less than its own length breaks the line on both sides too. Its missing part is drawn hatched where `missing` gives the time. Otherwise the line parts by a few pixels, and the readout says how much is missing.
- **Unknown is not zero.** Missing time reads "Unknown". A measured idle window sits on the baseline and reads "Idle".
- **Long ranges are averaged, and say so.** When there are too many windows to draw, each point is records divided by covered seconds for a UTC-aligned bucket. The shading spans the lowest to the highest window, so a short spike stays visible. Zoom in for single windows. Bucket size depends on the width of the chart.
- **Averaged rows are called averages.** Rows that add up several windows read "1 h average" in the text, legend, readout, spoken value and table, and the text adds that shorter changes are not visible. An hour still in progress is marked partial, not missing.
- **Partial points** have an open marker and state how much time they cover. Beside a gap the marker moves a few pixels sideways, to keep the gap open.
- **The scale is linear and starts at zero.** When a few points are over five times the usual level, a button limits the scale to the rest. Points above it get a triangle, and the text gives the limit and the true highest value.
- **Values are as observed.** Windows with sampling metadata are labeled, which does not prove the gateway samples. Nothing is multiplied.
- **Octets are refused.** Octets per second would read as bandwidth, which these windows do not measure.
- Times are UTC. Totals are exact at any size.

## Controls

| | Point | Select and zoom | Undo |
|---|---|---|---|
| Mouse | hover | drag; or **Select range**, then click two points | Reset zoom |
| Touch | tap or swipe | **Select range**, then tap two points or drag | Reset zoom |
| Keyboard | arrows, Page Up/Down, Home, End | Shift+arrows, then Enter; Enter alone zooms in | Escape, Reset zoom |

**A refresh does not end a selection.** Both ends are kept by UTC time, also when rows change size. If part of it leaves the range, it is shortened. If nothing is left, or its data is gone, it is canceled. Both are said on screen and to screen readers.

The plot is a slider to assistive technology, so each move announces the same facts as the readout. The data table holds the same points, 100 a page.

## Checks

From `dashboard/`. The browser tests need Playwright; CI uses 1.63.0.

```sh
node --test charts/tests/model.test.js
node charts/tests/browser.js     # also refreshes screenshots; NO_SCREENSHOTS=1 skips that
node charts/tests/measure.js     # draw time and memory
```

`npm test` and `npm run test:browser` run the first two, as does CI. `browser.js` also runs `integration.js`, which covers averaged rows and refreshes during a selection.

`tests/snapshots/` holds the drawing for each theme as SVG with final colors. Layout does not depend on fonts, so the files are identical from run to run and can be reviewed as a text diff or opened as pictures. After an intended change, run the browser tests with `UPDATE_SNAPSHOTS=1` and review the diff. They cover the plot, not the text and buttons around it. A separate test counts screen pixels to confirm that one missing minute stays visible at 1 hour, 24 hours and 30 days.

### Draw time and memory

One-minute windows, Chromium 159 in a Linux container, 31 December 2026. First draw is a single run; medians are over 30. Times include style and layout. "Phone" is a 390 px view with the CPU slowed four times, not a real phone.

| View | Range | Windows | Points | SVG elements | First draw | Redraw, median / worst | Pointer move | Chart memory |
|---|---|---|---|---|---|---|---|---|
| Desktop | 24 h | 1,392 | 281 | 42 | 6.5 ms | 1.7 / 2.6 ms | 0.3 ms | 0.3 MB |
| Desktop | 30 d | 41,187 | 348 | 49 | 22.9 ms | 7.8 / 22.8 ms | 0.3 ms | 3.4 MB |
| Phone | 24 h | 1,392 | 50 | 32 | 64.3 ms | 7.8 / 20.5 ms | 2.6 ms | 0.3 MB |
| Phone | 30 d | 41,187 | 63 | 40 | 97.9 ms | 55.9 / 114.0 ms | 3.0 ms | 3.3 MB |

The 30-day rows themselves use another 3.0 MB.

### Not tested

Firefox, Safari, a real phone, a screen reader, printing, and rows from a running read API.
