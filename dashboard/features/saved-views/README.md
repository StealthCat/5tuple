# Saved investigations and comparisons

[Desktop preview](screenshots/1366.png) · [Phone preview](screenshots/390.png)

The isolated panel captures the current flow investigation as a named, owner-only view. Choose a rolling interval or pin the currently displayed UTC end, then choose columns. Open restores a view. Reset restores working defaults without deleting saved views. Rename preserves the original expiry. Delete asks for confirmation. Private link carries only a random fragment key. Opening it requires a fresh owner and access check.

## Comparison

Compare uses the same filters and two adjacent intervals of identical elapsed duration. The current end is fixed or derived from the status clock once per comparison. Both windows are half-open UTC intervals. Local hours can repeat or disappear across daylight saving.

Each query requests one row and reads the server totals for the entire range across all sources. There is no source filter in v1. No rows are cached. Absolute and percentage changes use exact integer arithmetic, including counts above 2^53. A zero baseline shows the difference and no percentage. Missing coverage, gaps, detail loss, mixed sampling or a change of sampling state suppress changes. Even a matching reported state cannot prove identical sampling rates. The panel labels raw observations without scaling.

## Integration boundary

Load the shared UI, read client, handoff, flow filter model, model.js, saved.js and saved.css. Use a host with the sv-panel and fw-stack classes. Pass SavedViews.create the host and an options object with the following functions.

- session returns a stable, truthy in-memory epoch for the current authorized session. Change it on account or permission changes. The host must call handoff.clear immediately on sign-out or withdrawal.
- service accepts a command and AbortSignal and returns the read client's ok/data or kind shape. Map 401, 403, 404 and 409 to signed_out, denied, missing and incompatible. The [Go handler](../../../features/saved-views/README.md) checks access on every operation. No path is registered yet.
- api supplies status and flows. handoff provides shared cancellation. capture returns minutes, end_utc, shown_end_utc, filter and columns. Supply only a v1-representable all-source investigation.
- apply restores the definition and resolved UTC interval. reset clears the working selection. Neither callback should navigate to private values or write browser storage.

Call start on entry, clear on departure and destroy when unmounting. The shell must reserve the opaque fragment before canonicalizing routes. Registration and live explorer binding await the coordinated shell pass. The test preview runs only through the synthetic harness.

## Checks

From the repository root with Go, Node and Playwright available, run the following. Set FW_BROWSER to use a local Chromium executable. Append --update to the browser command only when refreshing screenshots.

```sh
node --test dashboard/features/saved-views/tests/model.test.js
node dashboard/features/saved-views/tests/browser.js
```

The browser suite runs the actual Go store through a pipe, using synthetic grants, a fixed clock and in-memory HTTP requests. It checks two owners, opaque links, fixed and rolling selection, pinned columns, reset, rename, deletion, late replies, revocation and reflow. The flow totals are synthetic. No deployment, shared test registration or live sign-in is involved.
