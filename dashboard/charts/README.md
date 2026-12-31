# Traffic chart

A time-series chart for summary files and live queries, in the [Current direction](../../design/direction/README.md). Plain JavaScript and SVG: no build, dependency or network use. Open [demo.html](demo.html) from disk to try it with synthetic data.

| 24 hours, light | 30 days, dark |
|---|---|
| ![24 hours with a spike and a gap](screenshots/desktop-light.png) | ![30 days with a missing day](screenshots/desktop-dark.png) |

Phone: [light](screenshots/phone-light.png), [dark](screenshots/phone-dark.png).

## Use it

Load `tokens.css`, `components.css` and `ui.js` from `../ui`, then `chart.css` and `chart.js`. It works with a content security policy of `script-src 'self'; style-src 'self'`.

```js
const chart = FlowChart.create(element, {
  label: 'Decoded records per second', // for screen readers
  metric: 'records',
  onZoom: (range) => {}                // { start, end } in milliseconds, or null after a reset
});
chart.update({
  range: { start, end },
  windows: FlowChart.fromSummary(rows, 'records'),
  gaps: [{ start, end, reason: 'expired' }],             // optional reasons: missing, expired, not_yet
  prior: { windows, shift: 86400000, label: 'Prior day' } // optional; shift moves it onto this range
});
```

| Call | Does |
|---|---|
| `FlowChart.fromSummary(rows, metric)` | reads rows from the offline viewer's parser |
| `FlowChart.fromApi(rows, metric)` | reads rows from the read API's windows query, as drafted in #66 |
| `chart.loading()` | dims the old drawing until the next `update` |
| `chart.resetZoom()`, `chart.destroy()` | |

To load finer data on zoom, fetch in `onZoom` and call `update` with the same `range`. Time without windows is drawn as a gap, so fetch the whole range again after `onZoom(null)`. New data keeps the zoom, the current point and the selection.

## What it shows

- **Rates** are a count divided by the measured duration, never by the length of the row.
- **Octets cannot be plotted.** Per second they would read as bandwidth. `metric: 'octets'` throws an error.
- **Gaps** of a second or more break the line and are hatched. They are unknown, not zero. Gaps too narrow to hatch still break the line, and appear in the strip below and in the text.
- **Zero windows** sit on the baseline and are described as measured zero.
- **Unavailable counts** (`null`) are treated as unknown.
- **Long ranges** are merged into points of equal length. The line is the average, and the band runs from the lowest to the highest window, so a one-minute spike stays visible in 30 days. A point never spans a gap.
- **Partial points** cover some unknown time and are marked in the strip. Their rate uses only the measured part.
- **Sampled values** are drawn as observed, and labeled. They are never scaled up.
- **The axis** is linear and starts at zero. If a few values dwarf the rest, a button caps the axis. Arrows then mark the higher points, and the text gives the real maximum.
- **Times** are UTC only.

A window that crosses the edge of the range is counted whole.

## Controls

| Input | Read a point | Zoom |
|---|---|---|
| Mouse | hover | drag |
| Touch | tap or swipe sideways | **Select range**, then swipe |
| Keyboard | Left, Right, Page Up, Page Down, Home, End | hold Shift to select, then Enter |

Escape clears the selection, then the zoom. **Show as table** lists every point and gap in the current view. Zoom in for single windows.

## Cost

Measured with headless Chromium on a 4-CPU Linux virtual machine. Drawing includes layout. Memory is what the chart keeps besides your data.

| Data | Windows | First draw | Later draws (median) | Memory |
|---|---|---|---|---|
| 24 hours, 1280 px | 1,410 | 9.7 ms | 3.4 ms | 0.30 MB |
| 30 days, 1280 px | 41,759 | 20.9 ms | 8.4 ms | 0.34 MB |
| 30 days, 390 px | 41,759 | 17.0 ms | 8.5 ms | 0.30 MB |

`node charts/tests/browser.js` prints these again.

## Checks

`npm test` and `npm run test:browser` in `dashboard/` include these. Snapshots cover light, dark, both high contrast themes and forced colors. They hold only the marks, not the text, so installed fonts do not matter. After an intended change, rewrite them and review the images:

```sh
node charts/tests/browser.js --update
```
