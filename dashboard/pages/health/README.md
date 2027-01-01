# Collector health

Tells silence, missing data, other senders, unsupported fields and decode problems apart. It reads the [read API v1](../../../contracts/api/README.md): status and windows only, never detail. No build, no dependencies. So far it has run only against synthetic data.

| Desktop | Phone, possible warm-up |
|---|---|
| ![Collector page, recovered problem](screenshots/desktop-light.png) | ![Collector page on a phone](screenshots/phone-light.png) |

Also: [in the live shell](screenshots/live-desktop.png), [live shell on a phone](screenshots/live-phone.png), [desktop, dark](screenshots/desktop-dark.png), [phone, dark](screenshots/phone-dark.png), [forced colors](screenshots/forced-colors.png).

## Use it from the shell

```js
const health = FlowHealth.create(element, { api: FlowApi.create(), now, handoff, links: { signin } });
health.draw(view);    // a FlowView view; call for each new view, and when now() changes while live
health.leave();       // when another page is shown; coming back checks access again
```

- `now()` gives whole UTC minutes of the service clock, such as `FlowLive.now`. The browser clock is never used.
- Load `read-api/client.js`, `read-api/decode.js`, `read-api/handoff.js`, `pages/overview/model.js`, `model.js` and `health.js`, in that order, and `health.css`. The overview's model supplies the request and trailing-time rules. Nothing in it is changed or copied.
- `handoff` is the live shell's [shared private state](../../read-api/handoff.js), and optional. The chosen source is kept there. Losing access here calls `handoff.clear()`, and losing it elsewhere clears this page through `handoff.onClear()`.
- `thresholds` overrides the defaults below. `links.guide` replaces the address of the pilot guide.

[`shell/live.html`](../../shell/live.html) is the live page. From `mocks/api`, run the command below, open <http://127.0.0.1:8088/shell/live.html> and choose Collector. `preview.html` is a small stand-in for the shell, used by the tests.

```sh
go run . -static ../../dashboard
```

## What each figure is a share of

| Figure | Share of | Without any |
|---|---|---|
| Refused | datagrams received | count only |
| Invalid, missing templates, fully decoded | accepted datagrams: received minus refused | count only |
| IPv4, IPv6, VLAN, interfaces | decoded records | not measurable |
| Sampling information | decoded records and options records | not measurable |
| Time covered | the range, without time that has not arrived yet | |

Fully decoded is accepted minus invalid minus missing templates. A datagram with a missing template can still contain decoded records. Below 100 datagrams the page gives both numbers, not a percentage. If a row reports more problems than accepted datagrams, it says that the counts contradict each other.

## Problem periods and recovery

Both use the [shared decode rule](../overview/README.md#shared-decode-rule): at least 10 covered minutes, 3 rows and 100 accepted datagrams.

- **A period** is where at least 5% had problems, in 3 rows or more. It is shown from its first to its last row with a problem, so it can be shorter than the 10 minutes of evidence around it.
- **Recovered** needs the same amount of evidence below 5% after the period. Less is called "better", never recovered.
- **Nothing is joined** across missing time or a change of source, also when the time is missing inside an average.
- **Silence proves nothing.** Time without accepted datagrams neither confirms recovery nor prolongs a problem.
- **Warm-up** is only ever "may be": for missing templates of up to 30 minutes that directly follow missing time, with nothing wrong before it.

Silence and refused datagrams are listed from 10 minutes. Brief problems are listed, but not called sustained.

## Not available

Queue use, dropped output and datagrams dropped before the collector read them are not in the read API. The page says so and never shows zero for them.

## Checks

From `dashboard/`. The browser checks need Playwright and use no network.

```sh
node --test pages/health/tests/model.test.js
node pages/health/tests/browser.js             # --update refreshes the screenshots
```

The browser checks also open the live shell with all three pages and the real handoff: range and filters kept, access lost on any page, and late answers.

[`fixtures.js`](tests/fixtures.js) builds 23 synthetic cases, and prints them as JSON when run.

Not tested: a real service, touch, screen readers, Firefox and Safari.
