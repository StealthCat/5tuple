# Overview

Answers three questions on one screen: is collection healthy, what changed, and where to look next. It reads the [read API v1](../../../contracts/api/README.md) through the [shared client](../../read-api/client.js). No build, no dependencies. So far it has run only against synthetic data.

| Desktop | Phone, with missing data |
|---|---|
| ![Overview, light theme](screenshots/desktop-light.png) | ![Overview on a phone](screenshots/phone-light.png) |

Also: [desktop, dark](screenshots/desktop-dark.png), [phone, dark](screenshots/phone-dark.png), [aggregate profile](screenshots/aggregate.png), [forced colors](screenshots/forced-colors.png).

## Try it

From `mocks/api`, then open <http://127.0.0.1:8088/pages/overview/preview.html>. Add `-scenario aggregate`, `gaps`, `stale` and so on for other states.

```sh
go run . -static ../../dashboard
```

`preview.html` stands in for the live shell page until that exists. Opened from disk it can't make requests and says so.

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
| Decoding problems | at least 5% of accepted datagrams in the newest unbroken stretch of 10 minutes or more, with 100 datagrams and problems in 3 rows |
| Missing time | the service reports a gap |
| Changed volume | 1.5 times up or down, with both periods 90% covered, 100 records in the earlier one, and sampling information in both or neither |

These are starting points, not proof of a fault. Equal sampling can't be proven from windows, so changed volume is never a warning.

## Rules it keeps

- **Unknown is never zero.** Missing time is marked and stays out of averages. A minute still on its way is left off.
- **Everything is observed.** Nothing is estimated or scaled up for sampling.
- **One newest answer.** A new range cancels the old requests, and late answers are dropped. Old numbers never appear under a new range.
- **A failed refresh keeps the old data, marked.** Losing the session or access removes it at once.
- **Filters stay in memory.** They can hold addresses, so they never reach the URL, history or storage. A reload clears them.
- **It asks only when needed:** once a minute while live and visible. Failed requests are repeated after 15 seconds, then less often, and never earlier than the service allows.
- **Without the right to detail**, rankings are hidden and never requested.

Requests use 5-minute rows above one day and hourly rows above a week. Rankings cover at most 24 hours.

## Until the chart is changed

- [#94](https://github.com/StealthCat/FlowWatch/issues/94): a refresh would drop a selection in progress, so the traffic card waits until it is finished.
- [#93](https://github.com/StealthCat/FlowWatch/issues/93): for averaged rows, the chart's own summary is replaced. The readout can still say "Windows from … to …".

## Checks

From `dashboard/`. The browser checks need Playwright and use no network.

```sh
node --test pages/overview/tests/model.test.js   # also runs the client's tests
node pages/overview/tests/browser.js             # --update refreshes the screenshots
```

The browser checks replay [answers recorded from the mock](tests/answers.json). After changing what the page asks, start the mock and record again:

```sh
MOCK=http://127.0.0.1:8088 node pages/overview/tests/browser.js
```

Not tested: a real service, touch, screen readers, Firefox and Safari.
