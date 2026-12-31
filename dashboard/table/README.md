# Investigation table

Open [index.html](index.html) from disk. The demo ranks 50,000 synthetic devices in a fixed one-hour window. It uses the [shared UI](../ui/README.md) and requires no build, server or network. The standalone summary viewer stays separate because aggregate windows cannot identify devices.

| Light | Dark |
| --- | --- |
| ![Desktop light](screenshots/desktop-light.png) | ![Desktop dark](screenshots/desktop-dark.png) |
| ![Phone light](screenshots/phone-light.png) | ![Phone dark](screenshots/phone-dark.png) |

## Investigate

- Filter across the underlying fields. Press a column heading to sort, then press again to reverse. Missing values stay last. Use Columns to choose fields or Compact to reduce row height.
- The identifier stays pinned. At 620 px and below the first enabled field appears beside it. Use the order menu to sort by any enabled field. Select a name for [all fields](screenshots/detail-dark.png).
- Tab through header buttons, checkboxes and names, or skip to pagination. On a name use ↑ and ↓ within the page, Enter for details and Escape to return. Space toggles a focused checkbox.
- Selection follows row IDs across pages and filters. The selected count includes hidden results. The modal preserves the current page, scroll offsets, filters and selection. Reloading clears investigation state. Only the shared theme preference persists.

## Connect another source

Reuse the section markup and local styles in index.html, with a single table per document. Call `investigationTable(section, columns, load)` from table.js after loading the shared UI. Supply at least two columns with `key` and `label`. The first identifies a row, the second sets the initial descending order. Optional properties are `numeric`, a text formatter `format(value)`, `badge`, `className` and a fixed positive `max` for a comparison bar. Change the accessible labels and explanatory text to match the data.

The async loader receives `{ filter, sort, descending, cursor }`. Return `{ rows, start, total, prev, next }` with a zero-based start, exact filtered total, unique stable row IDs in `id` and null for unavailable cursors. The table passes cursors through unchanged. Filter and sort changes start a fresh query. Only the latest response or failure updates results.

The demo adapter uses numeric offsets into an immutable snapshot, compares raw values and breaks ties by ascending ID. A live adapter must enforce the same ordering across a consistent snapshot and handle cursor expiry. No live API, authorization or storage is implemented here.

## Reproduce

With Node 24, Playwright and Chromium available, run `node tests/browser.js` from this directory. Set `CHANNEL=chrome` for installed Chrome. This refreshes the five screenshots. The test uses offline browser contexts, 320–1440 px viewports, light and dark modes, 100- and 1,000-row pages, out-of-order promises, duplicate keys, unknowns, literal markup, long IPv6 strings and keyboard return from details. Manual screen reader, other browser engines and physical touch devices remain unverified.
