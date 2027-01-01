# Overview

Answers three questions on one screen: is collection healthy, what changed, and where to look next. It reads the [read API v1](../../../contracts/api/README.md) through the [shared client](../../read-api/client.js). No build, no dependencies. So far it has run only against synthetic data.

| Desktop | Phone, with missing data |
|---|---|
| ![Overview, light theme](screenshots/desktop-light.png) | ![Overview on a phone](screenshots/phone-light.png) |

See the shell in [light](screenshots/live-shell.png) and [dark](screenshots/live-shell-dark.png) themes, plus [desktop, dark](screenshots/desktop-dark.png), [phone, dark](screenshots/phone-dark.png), [aggregate profile](screenshots/aggregate.png) and [forced colors](screenshots/forced-colors.png).

The collector ring measures distinct time in the full query. `OverviewModel.timeCoverage({ q, data })` clips gaps for the selected source to that interval and subtracts their union once. Pending time reduces the share but is labeled separately from missing time. A current collector can still have missing history. Both comparison periods must meet the coverage threshold. If there are no observations, the gap list is truncated or an average has unlocated missing time, coverage is unknown and the comparison is withheld.

Rates still divide counts by the sum of measured window durations, including whole windows that cross the end or overlap. The datagram trace uses up to 2,000 complete raw windows with known gap bounds. Bucket averages, truncated gap lists and partial windows keep the main chart and omit this miniature. The traffic chart uses its existing keyboard and pointer controls.

## Try it

From `mocks/api`, then open <http://127.0.0.1:8088/shell/live.html>. Add `-scenario aggregate`, `gaps`, `stale` and so on for other states.

```sh
go run . -static ../../dashboard
```

[`shell/live.html`](../../shell/live.html) is the live page. `preview.html` is a small stand-in for the shell, used by the tests. Opened from disk, neither can make requests, and both say so.

## Use it from the shell

```js
const overview = FlowOverview.create(element, { api: FlowApi.create(), links: { signin, setup } });
await overview.start();        // resolves once the service clock is known; until then the page shows why not
overview.now();                // whole UTC minutes from the service clock
overview.draw(view);           // a FlowView view; call for each new view, and when now() changes while live
overview.leave();              // when another page is shown; coming back checks access again
overview.filter();             // for the investigation page
```

- Page links are plain `#page=…` links. The drill-down has the id `drill`, which the shell already treats specially: Back returns to the frozen view.
- The overview keeps one random number in `history.state.flowFilter`. The shell must keep that key when it replaces the state of an entry.
- `thresholds` overrides the defaults below.

## What leads the page

| Finding | Shown when |
|---|---|
| Not reachable, signed out, no data yet, data stopped | the service says so |
| Decoding problems | at least 5% of accepted datagrams in the newest unbroken stretch of 10 minutes or more, with 100 datagrams and problems in 3 rows. The page gives the time of that evidence, and says so if nothing usable has arrived since |
| Contradicting counts | a window reports more problems than accepted datagrams |
| Missing time | the service reports a gap |
| Changed volume | 1.5 times up or down, with both periods 90% covered, 100 records in the earlier one, and sampling information in both or neither |

These are starting points, not proof of a fault. Equal sampling can't be proven from windows, so changed volume is never a warning.

## Shared decode rule

`read-api/decode.js` holds the rule for decoding problems, for this page and the collector page. It uses no DOM and no network.

```js
FlowDecode.DEFAULTS              // { decodeShare: 0.05, decodeDatagrams: 100, decodeSeconds: 600, decodeWindows: 3 }
FlowDecode.judge(rows, limits)   // window rows, oldest first
FlowDecode.history(rows, limits) // the same for every row, each judged with the rows up to it, in one pass
// null                                   too little evidence
// { inconsistent: true, from, to }       a row reports more problems than accepted datagrams
// { share, sustained, templates, seconds, from, to, last }
```

`from` and `to` bound the evidence, and `last` is the end of the newest row with a problem. Missing time and a change of source end a stretch. Time without accepted datagrams adds nothing, so silence never prolongs a problem or proves recovery.

## Rules it keeps

- **Unknown is never zero.** Missing time is marked and stays out of averages. Time still on its way at the end of a live range is left off, up to the service's freshness limit.
- **Everything is observed.** Nothing is estimated or scaled up for sampling.
- **One newest answer.** A new range cancels the old requests, and late answers are dropped. Old numbers never appear under a new range.
- **A failed refresh keeps the old data, marked.** Losing the session or access removes it at once. A sign-out noticed by any request wins over every other answer and cancels the rest.
- **Filters stay in memory.** They can hold addresses, so they never reach the URL, history or storage. A reload clears them.
- **It asks only when needed:** once a minute while live and visible. Failed requests are repeated after 15 seconds, then less often, and never earlier than the service allows.
- **Without the right to detail**, rankings are hidden and never requested.

Requests use 5-minute rows above one day and hourly rows above a week. Rankings cover at most 24 hours.

## Checks

From `dashboard/`. The browser checks need Playwright and use no network.

```sh
node --test pages/overview/tests/model.test.js   # also runs the tests in read-api/
node pages/overview/tests/browser.js             # --update refreshes the screenshots
```

The browser checks replay [answers recorded from the mock](tests/answers.json). After changing what the page asks, start the mock and record again:

```sh
MOCK=http://127.0.0.1:8088 node pages/overview/tests/browser.js
```

Not tested: a real service, touch, screen readers, Firefox and Safari.
