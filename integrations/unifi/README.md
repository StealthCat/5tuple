# UniFi inventory

A Go package that reads client names, uplink devices and networks from a UniFi Network controller. It changes nothing there.

It is off by default, and nothing in 5Tuple uses it yet. Until the site owner approves this source, use synthetic data only. See the [privacy policy](../../docs/architecture/privacy.md).

> [!IMPORTANT]
> Nothing here was tried against a real controller. The endpoints and fields below come from a copy of the Network API 11.1.61 schema in the third-party package `unifi-official-api` 3.11.1. They are **only partly confirmed** by Ubiquiti's public reference. See [what is open](#not-covered-yet).
>
> The exact reference for a console is in its own **Network > Integrations**. Compare it with the table below before the first use.

## What it reads

| `GET` under `/proxy/network/integration/v1/sites/{site}` | Fields | Becomes |
| --- | --- | --- |
| `/clients` | `id`, `type`, `name`, `ipAddress`, `connectedAt`, `uplinkDeviceId` | Name and uplink device |
| `/networks`, `/networks/{id}` | `id`, `name`, `vlanId`, `enabled`, IPv4 and IPv6 ranges | Network label |
| `/devices` | `id`, `name` | Name of the uplink device |

In that schema a client has no switch port, SSID, VLAN or network. The hardware address is not read.

## What counts as evidence

| Statement | Basis | Rule |
| --- | --- | --- |
| Name | `reported` by the controller | Valid only from the first to the last sighting. The schema does not say whether it is a hostname or a nickname, so its kind is `unclear`. |
| Uplink device | `reported` | A hint, because an unmanaged switch may sit between. A client that roamed has several, and the time between them stays open. The device has the name it had at each look. |
| Network | `inferred` from the address range | Counts from the moment the configuration was completely read until the next read, for less than 10 minutes, and never for an earlier time. If the next read fails, newer times have no label. The longest matching range wins. If a network or a range may be missing, no network is named, because the missing one could fit better. The same goes for a range given under the wrong address family. It also goes for every IPv6 address if a network has a delegated prefix, whose range is not given. A network that says it has no range at all, such as one that another router serves, does not count as missing. |
| Switch port | None | Always `unknown`, even if a port field appears |

| State | Meaning |
| --- | --- |
| `resolved` | One holder and one name |
| `conflict` | Two holders or two names at that time. For a network: equal ranges, or the flow's VLAN number disagrees. |
| `none` | A complete list fitted on one page, and none of the **connected** clients in it had the address. A device may still use it, for example one that the controller does not see. Said for the minute after that list or until the next one, never for earlier. |
| `unavailable` | Nobody looked then, the list had gaps or several pages, or the read failed |
| `disabled` | A switch is off, or the address is outside the approved networks. Nothing was asked. |

**Several pages prove no absence.** If one client leaves and another joins between two pages, the total stays the same and one connected client is never seen. So with more than 25 clients, a missing address is `unavailable`, never `none`, and a missing client keeps its earlier sightings for their normal time.

The same holds for networks: with more than one page, usually 25, there is no network label. The names of clients do not depend on it.

A list counts from the moment its last page arrived, not from the start of the refresh. So a client or network from an earlier page may have changed shortly before that moment, at most the 10 seconds that a refresh may last. It still counts as seen then.

When an address moves to another client, the earlier holder is forgotten, and the new one is never shown for the earlier time.

## Beside the device identity

`Enrich` takes an answer from [`integrations/identity`](../identity/README.md) and returns it with the inventory beside it.

- An unclear name or a nickname is only a label with its own times, in `Labels`. It gives, confirms and contradicts nothing, and no confidence changes. "Living room TV" can stand beside `lgwebostv`.
- Two clients holding the address at once make the answer a `conflict`.
- Only a name known to be a hostname is compared with a lease or PTR name of the same time. No UniFi field counts as one today.
- Devices are never joined. That still needs a lease for both addresses.

## Use it

```go
v, err := unifi.New(unifi.Config{
	Server: netip.MustParseAddrPort("10.0.0.1:443"),
	Name:   "unifi.example", // the host name in its certificate
	CA:     pool,
	Key:    key,
	Site:   "00000000-0000-4000-8000-000000000001",
}, unifi.Options{
	Switches: unifi.Switches{Detail: true, Identity: true, Inventory: true},
	Networks: []netip.Prefix{netip.MustParsePrefix("192.0.2.0/24")},
})
defer v.Close()

seen := v.Lookup(ctx, address, vlan, from, to) // vlan is 0 if the flow had none
both := unifi.Enrich(who, seen)                // who comes from integrations/identity
```

- Check the user's permission first. This package does not.
- Treat names as untrusted text.
- Use a key that can only read. Which role gives that is not confirmed yet, and the package cannot see what else a key allows.
- TLS is always verified. For a self-signed certificate, pass its authority in `CA`.

## When something is wrong

There is one attempt and no retry loop. The next attempt comes only when someone asks, after the wait below. The configuration is read before the clients. If it cannot be reached, the clients are still asked for, once.

| Answer | Effect | Wait |
| --- | --- | --- |
| 401, 403 | Everything is forgotten at once | 5 minutes |
| 429 | Earlier evidence stays until it expires | As `Retry-After` says, from 1 minute to 1 hour |
| 5xx, other codes, TLS, redirect, no answer | The same | 10 seconds, doubling up to 10 minutes |
| The caller leaves during a read | Reading stops at once. Earlier evidence stays until it expires. | 1 minute, as after a whole read |
| Changed path or envelope, pages that do not add up, too much data | Everything is forgotten at once, because earlier answers may have been misread too | As for 5xx |
| Changed or unknown entry, or a field given twice | The entry is skipped. The list counts as incomplete, so a missing client proves nothing. | None |
| The same entry twice, also on one page | The later one counts. The list counts as incomplete, because another entry may be missing. | None |

Lists are asked for in pages of 25, the default in Ubiquiti's reference. The controller may give smaller ones. Every page must then state the same size, and be full or the last one.

Only the exact spelling of a field counts. Errors are fixed text without names, addresses, keys or server responses.

## Limits

These are this package's own bounds, not Ubiquiti's.

| What | Limit |
| --- | --- |
| Clients | Only when someone asks. 1 minute after a successful read, or after one that the caller left. Sooner after a failed one, see above. |
| Networks and devices | 10 minutes after a successful read, together with the clients |
| One whole refresh | 90 requests, 10 seconds, 4 MB for each answer |
| Entries | 2,250 clients, 50 networks, 1,000 devices |
| Evidence, also of missing clients | 14 minutes, in memory only |

**The 90 requests are for one refresh, not for one minute.** If every refresh fails, they can start after 0, 10, 30 and 70 seconds, then ever more slowly, up to 10 minutes apart. So a controller that fails late in each read can get up to 270 requests in one minute.

Clients, networks and devices share the 90 requests, and each network needs one more for its details. So about 2,000 clients is an estimate, not a promise: many networks or smaller pages lower it. If the requests run out, the whole read is refused, and nothing is concluded from the part that was read.

Each request uses its own connection. On a kept one, Go repeats a request by itself if the connection closes, and more than 90 could go out. This costs one TLS handshake for each request.

**With more than 50 networks there are no client names either.** The networks are read first, and too many of them end the refresh and remove all evidence.

If the clock is set back, everything is forgotten, because its age is then unknown. `Close` stops a running request and forgets everything.

## Checks

```sh
go mod verify
go vet ./...
go test -race -count=1 ./...
```

The tests use invented data and a controller in memory. They open no network connection. Random invented histories are compared with what the mock really said, and identities are checked against the [read API contract](../../contracts/api/README.md).

Hosted CI runs the same checks for this module.

## Not covered yet

The lead checked the public reference for #36. It confirms the client list with its page fields, and the basic fields of a client and a network. The [public help](https://help.ui.com/hc/en-us/articles/45659771676695-Automate-Hotspot-Guest-Management) confirms the local base path, without naming a version. These points stay open:

- The network and device lists in version 11.1.61. They are confirmed for 10.6.109.
- The client fields `type` in a list and `uplinkDeviceId`, and that a client has no port
- The fields for the address ranges of a network. **Confirm them before any real use:** under another name, a network would seem to have no range, and a broader one could be named instead.
- Whether `name` is a hostname or a nickname
- A page larger than 25, the rate limit of a local controller, and whether `Retry-After` is sent
- The role that makes a key read-only
- A real controller, its certificate and its speed
