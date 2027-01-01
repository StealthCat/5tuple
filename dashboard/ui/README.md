# Shared interface components

The approved [Current direction](../../design/direction/README.md) as plain CSS and one script. Open [gallery.html](gallery.html) from disk to see every component and state. There is no build, dependency or network use.

| Light | Dark |
|---|---|
| ![Gallery, light theme](screenshots/desktop-light.png) | ![Gallery, dark theme](screenshots/desktop-dark.png) |

`screenshots/` also has phone, high contrast, forced colors and 200% zoom views.

## Add it to a page

```html
<link rel="stylesheet" href="ui/tokens.css">
<link rel="stylesheet" href="ui/components.css">
<script src="ui/ui.js"></script>
```

Load `ui.js` in `<head>` without `defer`, so a saved theme applies before the page appears. It works with a content security policy of `script-src 'self'; style-src 'self'`.

The offline viewer (`../index.html`) embeds the tokens, sparkline and motion styles, and `graphics.js` to stay portable. When editing these blocks, mirror them in the viewer. The unit suite compares the sources across line endings.

Load `graphics.js` before the page script to use `windowTrace(rows, start, end, value)`. Pass ordered windows with numeric start and end times in the same units as the bounds. The callback supplies a nonnegative measurement. The result contains a step path for a `0 0 100 30` viewBox and the peak, or null for absent or invalid measurements. Use `fw-spark` on the SVG and provide nearby values or an accessible label. The optional fifth argument tests whether a time difference separates windows. Only the offline viewer tolerates timestamp rounding.

`flowRibbons(svg)` draws the decorative paired strands in an empty, hidden-from-assistive-technology SVG with a `0 0 600 360` viewBox. Keep it outside plots. Use `fw-enter` on newly inserted panels. The effect runs for 220 ms and is omitted under reduced motion.

## Rules

- Take every color from `tokens.css`. A test rejects loose colors in `components.css`.
- Pair each status color with an icon and words. Pair data colors with line style: solid is observed, dashed is prior, hatched is missing.
- Show unknown as unknown. The formatters return "Unknown" or "Not measurable", never zero.
- Insert outside text with `textContent`.

## Components

| Need | Use |
|---|---|
| Page frame | `fw-header`, `fw-nav` with `aria-current`, `fw-main` |
| Button | `fw-button` plus `--primary`, `--quiet`, `--danger` or `--icon` (give icon buttons an `aria-label`) |
| Form field | `fw-field` around a label, `fw-input`, and `fw-field__hint`; checkboxes use `fw-check` |
| Card and figure | `fw-card`, `fw-total`, `fw-metrics`, `fw-empty`, `fw-loading` |
| Badge or notice | `fw-badge` or `fw-notice` plus `fw-good`, `fw-warn` or `fw-bad`; neutral by default |
| Table | `fw-table` inside a focusable `fw-table-wrap`; `data-density="compact"` for tighter rows |
| Dialog | `<dialog class="fw-dialog">` |
| Data marks | `fw-trace`, `fw-legend`, `fw-strip` |

Sort buttons are styled only. The working table is issue #13, and the chart is issue #12.

## Script

| Call or attribute | Does |
|---|---|
| `data-fw-theme` on a `<select>` | theme picker with values `system`, `light` and `dark` |
| `data-fw-open="ID"`, `data-fw-close` | open and close a dialog |
| `data-fw-icon="NAME"` | replaced by a decorative icon |
| `FlowUI.openDialog(dialog, opener)` | opens it, then returns focus to the opener, or to `<main>` if the opener is gone |
| `FlowUI.setBusy(button, on, label)` | loading state that keeps focus and ignores repeat presses |
| `FlowUI.setError(input, message)` | shows a field error linked to its input; an empty message clears it |
| `FlowUI.format` | `count`, `rate`, `bytes`, `percent`, `duration` and `time` (UTC) |

The theme choice is the only thing stored: the word `light` or `dark`, in local storage under `flowwatch.theme`. Choosing System removes it.

## Additions to the approved palette

The direction had no error color, and its rule color is too faint to mark the edge of a form field. Three roles were added for review:

| Role | Light | Dark |
|---|---|---|
| Error text / fill | `#a4262c` / `#fdeae9` | `#ffb4ad` / `#4a2326` |
| Neutral text / fill | `#435a60` / `#e6eded` | `#c3d3d5` / `#263c41` |
| Control outline | `#6f868b` | `#728b90` |

## Checks

`npm test` and `npm run test:browser` in `dashboard/` include these. They cover contrast of every token pair in use, theme persistence, dialog focus, busy and invalid states, reflow from 320 px, 200% zoom and text size, target size, visible focus and reduced motion.

Needs a browser with CSS `light-dark()`: Chrome 123, Firefox 120 or Safari 17.5, or later.
