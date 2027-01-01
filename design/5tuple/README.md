# 5Tuple dark themes

**See every flow**

I recommend **A · Navy** as the default. The blue traffic trace leaves warm colors available for warnings and invalid data. **B · Oxblood** gives the header and activity trace a warmer identity. Its coral trace is close to a typical alert color, so the labels, separate status rows and gap hatching matter particularly in that version.

Open [index.html](index.html) locally to switch between both studies with the radio buttons. Choose an image to inspect it at full size. These are design previews. The viewer has no new theme setting.

![Two matched desktop and phone views. Navy uses a blue trace on deep blue panels. Oxblood pairs a coral trace with charcoal panels. Both show an amber five-minute gap.](comparison.png)

| Option | Desktop | Phone | Colors |
| --- | --- | --- | --- |
| A · Navy | [Traffic overview](navy-desktop.png) | [Inspect first gap](navy-mobile.png) | [Navy tokens](navy.css) |
| B · Oxblood | [Traffic overview](oxblood-desktop.png) | [Inspect first gap](oxblood-mobile.png) | [Oxblood tokens](oxblood.css) |

Both show the same 84 synthetic windows and 9,324 decoded records. Follow the solid line for the measured rate and the dashed line for the average. Around 13:00 the line sits at zero. Later, the line breaks across a hatched interval. On the phone the selected interval says **5 min without a usable window**. The warning includes a count and a named action. Invalid datagrams and missing templates occupy separately labeled rows.

The [mark](mark.svg) uses five paths for the two addresses, two ports and protocol. It sits beside the text name and stays decorative. The CSS changes only colors. The viewer retains its existing timing tokens, zero-duration reduced-motion rules and forced-color shapes.

## Contrast checks

Ratios below use the relative luminance of opaque sRGB colors at normal contrast, rounded to two decimals. The chart background blends the soft surface into the panel. Both ends were checked.

| Foreground / background | Navy | Oxblood |
| --- | ---: | ---: |
| Body text / panel | 14.73 | 15.08 |
| Axis labels / panel | 9.93 | 10.03 |
| Axis labels / soft surface | 7.52 | 8.56 |
| Control outline / panel | 5.59 | 5.57 |
| Keyboard focus / panel | 9.15 | 10.50 |
| Keyboard focus / header | 14.80 | 13.16 |
| Traffic / panel | 7.00 | 6.24 |
| Traffic / soft surface | 5.29 | 5.32 |
| Average / panel | 7.90 | 10.11 |
| Average / soft surface | 5.97 | 8.62 |
| Success / success fill | 8.68 | 9.13 |
| Warning / warning fill | 10.02 | 9.91 |
| Error / error fill | 7.80 | 8.48 |
| Neutral / neutral fill | 8.44 | 9.89 |

For each palette, the 18 text pairs from the [UI tests](../../dashboard/ui/tests/ui.test.js) and 11 shape pairs including both chart endpoints and header controls cleared 4.5 at normal and increased contrast. These measurements cover the specified pairs. Review antialiasing, hardware displays, native zoom and screen readers separately before adoption.

## Reproduce the views

1. Make a disposable copy of [the standalone viewer](../../dashboard/index.html) from `3259d21`. Set the title and visible name to 5Tuple. Replace its inline mark with [mark.svg](mark.svg) and preserve `aria-hidden="true"`. Keep all scripts intact.
2. In the copy, append one study stylesheet inline at the end of the head and set `data-study="navy"` or `data-study="oxblood"` on the body. Keep the original content security policy. Use an offline context with system dark mode and reduced motion.
3. Capture with Windows Chrome 159, Playwright 1.62.1, scale 1, en-US, UTC and a clock fixed at 2026-12-01 14:00:20 UTC. Choose **Load synthetic demo**. At 1280 × 832 capture the overview. At 390 × 880 enable touch and tap **Inspect first gap** before capturing. Move the pointer away from the controls and let the tap highlight clear.

Each study also ran at 320 and 768 pixels, with increased contrast, forced colors and 200% CSS zoom. The checks covered gap and peak inspection, arrow navigation, range changes, table expansion, reduced motion and horizontal overflow. The comparison page uses local files only and works without JavaScript.
