# DNS lookup timeline

Lists the DNS lookups of one address, and says how far they support a name for one flow. **It is off, and not registered in the API.** The only source is a [mock](../../integrations/blockinator/README.md). The [page](../../dashboard/features/dns/README.md) opens as a preview with made-up data.

A lookup is never shown as a connection. Blockinator records no answers, so its history **never gives a flow a name**. The result is then "No answers recorded".

## Access

- Only an administrator gets a result. Anyone else gets the same refusal whether the feature is on or off.
- Detail, identity and DNS history must each be switched on. Otherwise nothing is read.
- Access is checked before reading and again before returning. If it was withdrawn in between, the result is dropped.
- Nothing is kept between requests.

The host passes in `Authorize`, which must read the current session each time. It must not log requests, addresses or names.

## Requests

Either an address with up to one hour, or an address with one flow. For a flow, the window runs from 15 minutes before its start to 2 seconds after, which allows for clock differences. The whole window must lie within the last 24 hours. So a flow that started more than 23 hours 45 minutes ago, or less than 2 seconds ago, is refused without reading anything. Without a start time reported by the exporter, nothing is read.

| State | Meaning |
|---|---|
| `disabled` | A switch is off |
| `no_source` | Switched on, but no supported source is connected |
| `unavailable` | The source failed. This says nothing about lookups |
| `ready` | The list, marked when it is cut off or the history starts too late |

## What a flow can get

The first row that applies is the result.

| Result | When | Names |
|---|---|---|
| `time_unknown` | The flow has no reported start | None |
| `reassigned` | The address changed device in the window | None |
| `no_answers` | No allowed lookup has a recorded answer | None |
| `incomplete` | The list is cut off or has a gap | None |
| `none` | No lookup seen. The device may have used its cache, another resolver or encrypted DNS | None |
| `blocked_only` | Every lookup was blocked | None |
| `client_unknown` | The address is not confirmed as one device | None |
| `ambiguous` | Answers for several names held the address | All of them |
| `incomplete` | Another lookup has no recorded answer or no name | None |
| `consistent` | One name's answer held the address within its lifetime | One, marked as not proof |
| `unmatched` | No answer held the address in time | None |

**One device** means that an operator listed the address in `Single` *and* the identity service saw one holder for the whole window. An empty list confirms nobody. Shared resolvers and forwarders must not be listed.

Filters work on the loaded list only and never change the result.

## Checks

```sh
go test -race -count=1 ./features/dns
go test -count=1 ./features/dns -args -update   # rewrites the answers used by the page
```

The tests cover shared and unlisted addresses, device cache hits, several names on one address, blocked lookups, IPv6, missing and expired answers, address reuse, every switch, and access withdrawn while reading. Answers and lifetimes appear only in invented data.

Not tested: a real DNS history, the real identity service, and a real flow.
