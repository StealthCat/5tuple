# Flow explorer

Use **Investigate** in [the live shell](../../shell/live.html) served from the same origin as [read API v1](../../../contracts/api/README.md). This page needs an existing authorized session and an available flows capability. It does not sign users in, enable collection or configure a service. The offline demo remains separate.

[Desktop](screenshots/1440.png) · [Phone with expanded details](screenshots/390.png)

## Find a flow

Choose up to 24 hours in the shell. The request uses a half-open UTC interval. Live time follows the service clock. Next pauses a live range before following the opaque cursor. Each subsequent page repeats the same query with the appropriate cursor. Going from page two to page one starts a new snapshot because v1 provides no cursor for page one. After a 410, restart explicitly. No earlier rows are reused.

Choose a field and enter comma-separated alternatives. Different fields must all match. Apply replaces that field. Remove a chip or reset the filters to widen the query. Use IP literals or network prefixes without host bits. Family is 4 or 6, protocol is numeric, direction is ingress or egress at the observation point. Interface and VLAN match either side. There is no directional VLAN pair or source constraint in v1. The explorer names the broader scope and uses the server totals across pages. It never filters a partial page by source.

Use Tab and Shift+Tab to move between actions, Enter to apply, and Space or Enter to expand a row. Columns changes what the list shows. Details shows the returned fields and observation time basis. Missing fields in selected columns say “Not reported”. Zero, unknown and unsupported have separate meanings. Sampling evidence is shown without scaling counts. Endpoint pivots replace the address constraints and preserve the remaining fields.

## Shared navigation

The shell owns one [handoff](../../read-api/handoff.js). Its selection contains a v1 filter or an empty object, optional source context, optional open device address and a short plain-text reason for broader results. Keep all values in memory. The only handoff value in history.state is an opaque flowFilter key. Reload discards private selections. The shell URL carries only its ordinary page, UTC minute range and zone.

- Use `FlowLive.handoff.get()` for a copy. `set(selection)` pushes a complete new selection. Merge existing filter keys explicitly. Pass `{ replace: true }` as the second argument to update the current entry. The shell calls `restore()` on navigation. A missing saved key sets lost.
- Use `FlowLive.investigate({ range, source, filter, reason })` for one navigation. Supply whole UTC minutes as v1 from_utc and to_utc strings in range. It returns false for invalid, future or overlong intervals. Unknown filter keys block the query until removed.
- Use `FlowLive.status(signal)` for a fresh permission check and shared clock update. `FlowLive.now()` returns whole UTC minutes. Register cancellation and DOM cleanup with `handoff.onClear(stop)` and call `handoff.clear()` on sign-out. This clears every in-memory history entry. Do not put addresses, filter values or cursors in links, logs or browser storage.

## Offline verification

From the repository root with Node and Playwright installed, run the following. FW_BROWSER can point the focused suite at a local Chromium executable. Pass --update to the browser script only to refresh its two screenshots.

```sh
node --test dashboard/pages/flows/tests/model.test.js
node --require ./dashboard/tests/offline.js dashboard/pages/flows/tests/browser.js
node dashboard/tests/run.js unit
node dashboard/tests/run.js browser
```

The focused browser suite opens the real shell with intercepted same-origin responses. The isolated runner copies only dashboard files. Its [fixture](tests/fixtures.json) contains the admin status, flows response and first large-counter row from [API examples](../../../contracts/api/examples.json). The test varies IP family, missing fields, paging, coverage, permissions and delivery order locally. It checks query construction and presentation. Server matching and snapshot enforcement belong to the separate api/read suite. No live session, production database, external gateway or real addresses are used.
