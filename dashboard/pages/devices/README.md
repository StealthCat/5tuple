# Devices

Lists the addresses seen in traffic and shows one address over time. It uses [read API v1](../../../contracts/api/README.md) from the same origin and needs an administrator session on a site with detail switched on. Viewers and sites that offer totals only get an explanation, and no detail request is sent.

[List](screenshots/list-desktop.png) · [List on a phone](screenshots/list-phone.png) · [One address](screenshots/detail-desktop.png) · [An address that changed hands, on a phone](screenshots/detail-phone-dark.png)

## Names

An address is not a device. The list shows plain addresses at once and looks up no names. **Show name** asks about one address, and opening an address asks the same question once. Closing the row, choosing another address or range, leaving the page or signing out cancels it.

A name replaces the address as the heading of its page only if all of this is true. The list always keeps the address.

- It comes from a DHCP lease or an inventory, with high confidence.
- Both its start and its end are reported.
- They cover the whole selected range.

| Shown | Meaning |
| --- | --- |
| DHCP lease covers this range | The three points above hold |
| Likely … | Covers the range, with less confidence |
| Part of the time … | Covers part of the range. The rest may be another device |
| Undated name … | A date was not reported, so it proves nothing about the whole range |
| Not … at this time | The name belongs to another time |
| Called … now | A current DNS name. It says nothing about the past |
| Changed hands | Different leases, one after the other |
| Names disagree | The sources name different devices |
| No name | The sources answered and had none |
| Name unknown | The lookup failed. There may be a name |
| Not looked up | Lookup is off, or the address is outside the approved networks |

Addresses are never joined, even if they share a name. That includes the IPv4 and IPv6 addresses of one device.

## Numbers

- Counts are exact and as observed. Sampled traffic is marked and never scaled up. "Not reported" is not zero.
- A record counts for both of its addresses. Records from an address to itself count twice in "Sent and received".
- Missing time is hatched and never drawn as idle.
- An address without records reads "Unknown" if nothing is known about the range, "None seen" if only a part is known, and "0 records" only if all of it is known. Minutes still on their way are not known yet, also in a live range, and neither is a start that is no longer kept.
- The list holds at most the 100 highest addresses and says how many are left out. A network filter matches either side of a record, so the page hides the other sides.
- The chart of one address shows all its traffic. The API can't narrow it by other filters. Peers and protocols do follow them.

## When access ends

The page reads the status before every request for records. The shell also calls `revalidate()` with its look at the session, every 30 seconds and on return to the tab, for live and paused ranges. That reads only the status, one check at a time, and never extends the session.

- **Access confirmed:** nothing changes.
- **Access gone, or the status can't be read,** also because of an outage: addresses, names, selection and pending answers are cleared. The time range stays. Nothing is asked for again, not even when access is back or a live minute passes, until a person presses **Try again**, goes Back or Forward, changes the view or opens the page anew. The status is read first then too. After a lost session the page offers **Sign in** instead. **Try again** keeps the keyboard focus while minutes pass and after another refusal. Once it works, the focus moves to the heading of what appeared.

A stored policy that withdraws detail is noticed only once the service reports it in the status (#173).

## Use it in a shell

**Devices** in the [live shell](../../shell/README.md#live-page) uses this page ([desktop](screenshots/shell-desktop.png), [phone](screenshots/shell-phone.png)). `shell/live.js` connects it to the shared clock, selection, session and time range.

`FlowDevices.create(host, { api, session: { status, now }, handoff, investigate, links })` returns `draw(view)`, `leave()` and `revalidate()`. `handoff` is the shell's [FlowHandoff](../../read-api/handoff.js). Its `device` is the open address. `investigate` opens the flow explorer, like `FlowLive.investigate`. Addresses, names and filters stay in memory. They never reach the URL, the title, browser storage or the console.

## Checks

From `dashboard/`, with Node 22 and Playwright:

```sh
node --test pages/devices/tests/model.test.js
node --require ./tests/offline.js pages/devices/tests/browser.js
```

Add `--update` to the second command to write the screenshots. All data is synthetic. [preview.html](preview.html) stands in for the shell. `tests/shell.js` is part of the same run and opens the real live shell with a made-up service: navigation, exact ranges, the keyboard, disabled and unavailable names, and sign-out. `tests/access.js` is part of it too. It ends access in every way the status can, and compares unknown, partly known and real zeros.
