# Networks

Shows how much observed traffic crosses the boundaries between your networks, and where the gateway cannot see. It needs flow detail. Without it, the page shows summary counts only and never asks for flows.

[Live shell](screenshots/live.png) · [Desktop](screenshots/desktop-light.png) · [Phone](screenshots/phone-dark.png) · [Partial answer](screenshots/partial.png) · [No networks listed](screenshots/no-list.png) · [Summary only](screenshots/summary-only.png)

Open **Networks** in the [live shell](../../shell/live.html). `preview.html` opens from disk and replays synthetic cases without any request.

## List your networks

5Tuple does not know your networks, so type them on the page, one a line:

```text
Clients = 192.0.2.0/24, 2001:db8:10::/48, VLAN 10
Cameras = 192.0.2.128/26
```

- The longest matching prefix wins, for IPv4 and IPv6.
- The VLAN is optional. If the gateway reports a different tag for a record, the record is shown as conflicting.
- A prefix listed for two networks is accepted, and its records are shown as conflicting. Any other error refuses the whole list and names the line.
- The list stays in the tab's memory. It is never sent, saved or put in the address. Reloading, signing out or losing access clears it, together with the filters and hand-over shared by all pages. Access counts as lost when the service says that detail is switched off or not permitted, or answers 401 or 403. An outage clears only the detail on screen.
- Limits: 64 networks and 256 prefixes.

## What is counted

| Shown | Meaning |
|---|---|
| Network | Worked out from the address. It does not prove a VLAN, switch port or device |
| VLAN tag, interface | Only what the gateway reported, kept apart for each source. Never filled in from addresses |
| Outside | A valid address that no listed prefix holds |
| Unknown | No usable address, or one that names no network, such as multicast or link-local |
| Conflicting | The prefix is listed twice, or the VLAN tag differs from the list |
| None seen | No stored record. Not proof of no traffic |
| Not reported | Records exist, but none gave this number. Not zero |

- Each record is in exactly one cell, from source to destination, so cells add up once. In the ranked list, a record between two networks counts for both.
- Sums are exact. They are not scaled for sampling, and running totals are never added.
- If the gateway meters the same packets on both sides, they are stored twice. The records cannot show that, so the page says it may be so.
- Traffic that stays within one network usually never reaches the gateway.

## Partial answers

The page reads at most the newest 5,000 records, 200 at a time. You can stop earlier. What was not loaded is then a line of its own, which makes up the difference to the service's total, and the tables are marked partial.

- **A live range is not read again by itself.** The page says which time it loaded. Use Refresh. Once a minute it only asks whether detail is still allowed, and removes it if not.
- **Very large ranges** are refused by the service, above 50,000 stored records. It gives the same answer as in an outage, so the page names both causes and offers a shorter range.
- **Large ranges are slow.** The service reads the whole range again for every page.
- **Minutes without a record** are reported as missing. That can also be a quiet time.
- If records expire while loading, the page drops everything and starts once more.
- If the service sends the same page or the same page token twice, loading stops and nothing is shown.

## Opening the flow list

Filters can only include, so the flow list may show more than the cell. The page says why before you open it, and the same text appears there. VLAN tags, interfaces, and unknown or conflicting records have no link, because no filter fits.

## Use it from another page

`FlowNetworks.configure(list).match(FlowNetworks.parseAddress(text))` returns the longest matching prefix with its `owners`, or null. It has no page or storage of its own.

`FlowNetworksPage.create(root, { api, handoff, investigate, links })` returns `draw(view, end)` and `leave()` for the shell.

## Checks

From `dashboard/`:

```sh
node --test features/networks/tests/model.test.js
node --require ./tests/offline.js features/networks/tests/browser.js
```

`--update` on the second command refreshes the screenshots. `tests/matrix.js` holds 22 synthetic cases with hand-written expectations.
