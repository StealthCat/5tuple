# Interactive record rate

Open [index.html](index.html) from disk. The two synthetic examples cover 24 hours in five-minute buckets and 30 days in hourly buckets. Both include two gaps, measured zeroes, a sampled peak and a final bucket split into two partial windows. No server, external assets or live data are required.

| Range | Desktop | Phone |
| --- | --- | --- |
| 24 hours | [Light](screenshots/day-1440-light.png) · [Dark](screenshots/day-1440-dark.png) | [Light](screenshots/day-390-light.png) · [Dark](screenshots/day-390-dark.png) |
| 30 days | [Light](screenshots/month-1440-light.png) · [Dark](screenshots/month-1440-dark.png) | [Light](screenshots/month-390-light.png) · [Dark](screenshots/month-390-dark.png) |

## Inspect and zoom

Hover or tap to inspect a window. Drag horizontally to zoom to whole windows, or tap a point, **Start selection**, a second point and **Zoom to selection**. Vertical touch scrolling stays available.

Tab to the plot. Arrows move one window or gap, Page Up and Page Down move ten, and Home and End move to the first and last. Press Enter or Space at each boundary to zoom. Escape or **Reset** restores the full range. The initial cursor selects the highest observed rate. **Window data** provides the same visible range as a paginated table, including gaps, timestamps, counts, rates and evidence.

## Use from another page

Load the [shared UI](../ui/README.md), then `chart.css` and `chart.js`. Give each chart an empty container. Destroy the instance before replacing its contents or mounting a new query result.

```js
const plot = FlowChart.mount(document.querySelector('#history'), [
  {end_utc: '2026-11-01T00:05:00Z', seconds: 300, records: 3000},
  {end_utc: '2026-11-01T00:10:00Z', seconds: 300, records: 0}
], 'Decoded records');
// On teardown
plot.destroy();
```

- Pass validated, ordered, non-overlapping windows. Project [summary v1](../../docs/summary-v1.md) to the three fields above. For query data, use `end` in Unix milliseconds instead of `end_utc`. Exclude unavailable buckets. The extent runs from the first start to the last end. Leading and trailing gaps outside that extent are unknown.
- Supply positive elapsed seconds and a nonnegative safe integer count. Totals use BigInt. Unsupported counts and ambiguous overlaps raise RangeError. The caller owns schema validation, duplicate handling and error reporting. Timestamp labels have millisecond precision.
- Optional `prior` is an aligned previous-period rate in records/s. Omit unknown comparisons. Set `partial` or `sampled` only with evidence. Summary sampling metadata alone cannot establish sampling. The demo invents these flags separately.
- Rates use each window's actual seconds. The linear axis includes zero and the maximum of both series. Measurements remain unscaled. Hatching breaks the traces at missing time, a baseline segment means measured zero, and a short coverage bar marks a partial window. Selecting only a gap yields an unknown total. No throughput or loss estimates are derived.

## Checks and measurements

From the repository root with Node 20+, Python 3.10+ in a virtual environment and Chrome installed, run

```sh
node --test dashboard/charts/chart.test.js
python -m pip install playwright==1.66.1
python dashboard/charts/browser.py
```

The browser check compares the complete SVG markup digest and resolved series, axis, marker, gradient and panel colors for eight snapshots, checks for network requests and script errors, and exercises pointer, touch, keyboard, table, outlier, long label, missing and empty states. Use `--update` only to intentionally replace the baselines and review the diff. The PNGs are visual review evidence. Chrome occasionally rasterized the same shaded area differently, so the automated check compares the pre-raster chart and theme instead of PNG bytes. Use the tested Chrome version for stable SVG serialization.

Local Windows run with Chrome 159.0.8154.113, software rendering, device scale 1, reduced motion and a 960 px viewport height

| CSS width | Dataset | Median mount and layout | JS heap after GC | Change after repeats |
| --- | --- | ---: | ---: | ---: |
| 1440 | 24 hours | 2.80 ms | 2,330 KiB | +49 KiB |
| 1440 | 30 days | 5.50 ms | 2,570 KiB | +30 KiB |
| 390 | 24 hours | 2.60 ms | 2,330 KiB | +50 KiB |
| 390 | 30 days | 4.95 ms | 2,507 KiB | +31 KiB |

One warm-up and 20 timed replacements include teardown, fixture generation, SVG construction and a synchronous layout read. Rasterization and display latency are excluded. Heap values measure the page's JavaScript heap via Chrome DevTools Protocol before and after 21 replacements with forced collection. They exclude native DOM and GPU memory. These synthetic measurements do not establish a production limit. The 30-day example expects hourly aggregation. Physical phones, screen readers, other browsers and live API integration remain unverified.
