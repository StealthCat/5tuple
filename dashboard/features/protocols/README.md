# Protocols and ports

Live page for #33: which transport protocols and destination ports were observed, what each label rests on, and a link to exactly the counted records. It is in the live shell as "Protocols". Open [preview.html](preview.html) from disk to see it with synthetic records.

| Evidence | Meaning |
| --- | --- |
| Reported | The records carry this protocol number or destination port |
| Tentative | The registered name of the port on that transport, shown as `https?`. Anything can use a port |
| Missing | The value is absent, unknown or unsupported |
| Not available | Application. Flow v1 has no such field, and the page never guesses one |

- TCP 443 and UDP 443 are separate entries. Port 443 is never called encrypted. Port 0 is a value. Protocols without ports, such as ICMPv6, never get one.
- Every total comes from the service and each record counts once. If a port list does not add up to its protocol, the page reads once more and then says so.
- Records without a protocol or port have a count and a trend but no link, because v1 cannot filter for them. If a list is cut at 100 entries, v1 gives no separate bytes for "other" and "missing". The page then says "Not separable".
- v1 ranks destination ports only, so replies appear under high ports. It has no series by protocol, so a trend is up to 12 small requests, one at a time and only after someone selects an entry. Time without stored data is a gap, not zero.
- While the shell follows live data, this page keeps its range until someone presses Refresh. That also holds when nothing matched or the time is unknown: the range, the filter and Refresh stay visible.

## Interface

`FlowProtocolsPage.create(host, { api, handoff, investigate, links: { signin } })` returns `draw(view, end)`, `leave()` and `revalidate()`, like the other live pages. Load `read-api/client.js`, `read-api/handoff.js`, `pages/flows/model.js` and both `charts` scripts first. Filters stay in the shared handoff and are cleared with it.

The live shell calls `revalidate()` with its session check, every 30 seconds and on return to the tab, also for a fixed range. It reads the status only. With access nothing changes. Without it, or if access cannot be checked, the page is emptied and nothing still on its way is shown. A 503 for a query can mean unavailable storage or a range above the 50,000-event limit of v1, which counts records before the filter. The page does not guess which, and never asks for a shorter range by itself.

## Tests

From `dashboard/`:

```sh
node --test features/protocols/tests/model.test.js
node features/protocols/tests/browser.js
```

The browser suite also runs the page in the real live shell with intercepted requests ([shell.js](tests/shell.js)). Both are part of the dashboard runner.

Add `--update` to refresh the [desktop](screenshots/desktop-light.png), [dark](screenshots/desktop-dark.png) and [phone](screenshots/phone-light.png) screenshots, and the page in the live shell on a [desktop](screenshots/shell-desktop.png) and a [phone](screenshots/shell-phone.png). Port names were compared with the system services list and an npm copy of the IANA registry, not with the registry itself.
