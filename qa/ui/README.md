# Offline dashboard regression checks

Run from this directory. The commands below install the Playwright version pinned in [package.json](package.json). Set `FW_BROWSER` to the Chrome executable you want to compare.

The [42 reference images](https://github.com/StealthCat/5tuple/pull/149) were captured on Windows with Segoe UI, Node 24.22.3, Playwright 1.62.1, pngjs 7.0.0 and headless Chrome 159.0.8154.113. Playwright 1.66.1 also matched all 42 images with that same Chrome executable. Use the capture environment to investigate differences. Browser versions, native controls and font rendering can affect pixels. Other platforms remain unqualified.

```powershell
npm install --no-package-lock
$env:FW_BROWSER = 'C:\Program Files\Google\Chrome\Application\chrome.exe'
npm test
```

With dependencies already on the Node search path, run the two commands directly.

```sh
node --test ../../dashboard/ui/tests/ui.test.js
node run.js
```

Only dependency installation needs network access. Tests use local files, offline contexts, the repository's synthetic demos, one in-memory device rename and an invalid in-memory summary. Each size and theme gets fresh storage. The clock is fixed at 2026-12-01 14:00:20 UTC with en-US, scale 1 and reduced motion.

## Coverage

Each light and dark run captures seven states at 360×844, 768×1024 and 1440×960. Each page starts with the explicit System choice. The runner verifies the resulting Light or Navy page background before capture. The shell provides the overview and custom time filters. The table provides long-name details with an IPv6 address and a no-match result. Onboarding provides first run and invalid import. The chart demo provides synthetic traffic ranges. Modal images use the viewport. Other images cover the page.

The [standalone viewer](../../dashboard/README.md#screenshots) and shared UI suites cover Oxblood separately at desktop and phone sizes. The shared suite also checks first paint, stored choices, blocked storage and synchronization between tabs on a synthetic origin.

The same journeys also run at 320 CSS pixels and desktop 200% CSS zoom without images. Checks cover page and dialog overflow, a primary target of at least 24×24 CSS pixels per state, reduced motion, selected accessible roles and names, chart keyboard readout, forward and reverse onboarding focus, visible outlines, help dialog entry and focus return.

Shared UI tests cover normal and high contrast text, focus and chart token pairs. Rendered text sampling uses WCAG relative luminance on opaque RGB surfaces with a 4.5 to 1 minimum for normal text and 3 to 1 for large text. Automation covers a subset of WCAG 2.2 AA.

## Reviewing failures and updates

The [intermittent phone corner difference](https://github.com/StealthCat/5tuple/pull/117#issuecomment-8270621419) was observed with Playwright 1.62.1 and [independently with 1.66.1](https://github.com/StealthCat/5tuple/pull/149#issuecomment-8272592954). In `phone-dark-empty`, 12 pixels differed at the two upper corners of the investigation card (x = 15–20 and 339–344, y = 171–176). Compare the actual coordinates and record the failure even if an unchanged replay matches. The same thresholds apply to every pixel.

1. Run comparison first. Missing images, dimension changes, alpha differences and any pixel differing by more than one level per RGB channel fail. The one-level allowance handles observed raster rounding.
2. For each reported visual failure inspect `artifacts/<size>-<theme>-<state>/`. Compare `actual.png`, `expected.png` when available and `diff.png` with changed pixels in pink. Artifacts are ignored and persist between runs. Use the current failure list. Accessibility failures report the assertion directly.
3. Reproduce differences in the reference environment. Fix unintended changes. For approved changes run `npm run update` to regenerate the set, inspect the Git diff across sizes and themes, then run `npm test` twice. Commit only reviewed baselines with the reason and environment.
4. To verify detection locally, temporarily set the main element's transform to translateY(12px) immediately before the phone light overview screenshot, then clear it immediately afterward. Run without update. On 8148ee76 this failed only phone-light-overview with 137,135 changed pixels. Remove both temporary lines and confirm the original baselines pass.

## Manual review checklist

Record OS, browser, device, assistive technology and pass, fail or untested for each item.

- [ ] Tab and reverse through every journey. Check logical order, visible unobscured focus, Escape, modal containment and focus restoration.
- [ ] Use NVDA with Chrome and VoiceOver with Safari. Listen for meaningful control names, error and empty announcements, chart values and table equivalents.
- [ ] Use native 200% and 400% browser zoom from 1280px and enlarge text separately. Inspect clipped labels, wrapping, sticky content and scroll reachability.
- [ ] Check real touch targets, spacing exceptions, both orientations and alternatives to dragging.
- [ ] Inspect forced colors, hover and focus states, composited backgrounds, chart distinctions without color and reduced motion at OS level.
