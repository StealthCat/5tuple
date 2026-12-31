# First launch

Open [index.html](index.html) locally. This entry point uses the shared [Current components](../ui/README.md). No server or build is needed.

- **Synthetic demo** starts with one invented window. Explore opens the independent [navigation demo](../shell/index.html). It passes no file contents or source selection.
- **Local file** validates UTF-8 [summary v1](../../docs/summary-v1.md) JSON Lines up to 8 MiB. Choose a file, then use Replace file to try another. One invalid nonblank line rejects the entire replacement and leaves the last good view available. Error messages omit filenames and raw values. The full [offline viewer](../index.html) can inspect files line by line.
- **Configured live source** simulates a read-only collector with a selectable state. It creates a synthetic one-minute sample on each refresh. There are no endpoint settings or network requests. The page cannot modify a gateway.

The preview uses the latest timestamp, taking the last row on a tie. It retains a projected window, the number of windows and their typical duration in page memory. It never stores file contents, identifiers or paths in browser storage or links. Switching modes preserves a valid import until **Clear import** or page exit. Clearing also cancels an in-flight read, releases the file input and replaces the displayed counts with the labeled demo. The original file remains on disk.

The status describes the newest window only. A window is stale after the greater of two minutes and three typical intervals, using the same upper median as the viewer. The preview distinguishes silence from a reported idle window. Rejections describe the collector’s sender check. Missing templates do not prove a restart. Sampling metadata alone cannot establish coverage. The demo is frozen, while local and simulated status refresh every ten seconds.

## Checks

Run from the repository root with Node 24 and Playwright available to Node. Use bundled Chromium or set `FW_BROWSER` to an installed Chrome executable. Exact large integers require JSON parse source context. Browsers without it reject unsafe counts instead of displaying rounded values.

```sh
node --test dashboard/onboarding/tests/source.test.js
node --require ./dashboard/tests/offline.js dashboard/onboarding/tests/browser.js
```

The first command exercises the shared summary cases and state rules. The second checks keyboard setup, reopening help, replacement failure and recovery, all simulated states, clearing during a delayed read, reload, local storage, external requests, responsive layout and the shell link. To regenerate the four images, explicitly set `UPDATE_SCREENSHOTS=1` for the browser command. Ordinary runs leave screenshots untouched.

[Desktop](screenshots/demo.png) · [Phone](screenshots/phone.png) · [Failed replacement](screenshots/failed-import.png) · [Waiting for a template](screenshots/pending.png)
