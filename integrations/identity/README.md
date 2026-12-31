# Device identity

A Go package that finds which device held an address **at the time of a flow**. It reads DHCP leases from a Technitium DNS Server and PTR names from a private DNS server. It changes nothing on either one.

It is off by default, and nothing in FlowWatch uses it yet. Until the site owner approves this source, use synthetic data only. See the [privacy policy](../../docs/architecture/privacy.md).

## What counts as evidence

| Evidence | Proves | Confidence |
| --- | --- | --- |
| DHCP lease that covers the time | This device held the address then. The device chose its own name. | `high` |
| The same, but the lease server was last asked over a minute earlier, or a source disagrees | The lease may have changed since | `medium` |
| PTR name | What the address is called **now** | `low` |

- **A PTR name is never used for the past.** For an older flow it is only in `Labels`, which is not part of the JSON.
- **Before the current lease starts, the holder is unknown.** The lease server only lists current leases, so there is no proof for earlier flows. If the server moves the start at every renewal, this covers less time but is never wrong.
- **Evidence is judged after waiting.** If a name or lease ends while a lookup runs, or the address gets another holder, the late answer is neither returned nor kept. A PTR name with a time to live of zero is therefore not used.
- **Two devices are never joined by name.** `SameDevice` needs a lease for both addresses. A temporary IPv6 address with a familiar PTR name stays separate.

| State | Meaning |
| --- | --- |
| `resolved` | One name, or several that agree. `nas` and `nas.example` agree. |
| `conflict` | More than one holder, a PTR name that does not match the lease, or several PTR names and no lease name. Show the address. |
| `none` | The sources answered, but had no name for that time |
| `unavailable` | No name was found, and a source failed or its answer came too late |
| `disabled` | Switched off, or the address is outside the approved networks. Nothing was asked. |

States, names and JSON follow the [read API contract](../../contracts/api/README.md).

## Use it

```go
dns, err := identity.NewDNS(netip.MustParseAddrPort("127.0.0.1:53"))
token, err := identity.ReadToken("/path/to/token")
leases, err := identity.NewTechnitium(identity.TechnitiumConfig{
	Server: netip.MustParseAddrPort("127.0.0.1:5380"),
	Token:  token,
})
r, err := identity.New(identity.Config{
	Enabled:  true,
	Networks: []netip.Prefix{netip.MustParsePrefix("192.0.2.0/24")},
	Leases:   leases,
	PTR:      dns,
})
defer r.Close()

who := r.Resolve(ctx, address, from, to) // the same time twice for a single flow
```

- Check the user's permission first. This package does not.
- Treat names as untrusted text.
- Either source can be left out. Other lease servers can implement `LeaseSource`.
- Give the token its own Technitium user with only the permission to view the DHCP server. The package sends one kind of request, but cannot see what else a token allows.
- For a server on another computer, set `Name` to the host name in its certificate. Plain HTTP works on loopback only.
- Set `Zone` if the server reports lease times without a UTC offset. Without it, those leases are ignored, because a wrong guess would name the wrong device.

## What leaves the computer

- **Only approved addresses are looked up.** Addresses of internet peers never are.
- **Sources must be private or loopback IP addresses.** The system resolver, proxy settings and redirects are not used.
- **DNS queries do not ask for recursion**, and only authoritative answers count. A server that follows the standard then answers from its own zones and does not pass the address on. Check this for your server, above all if it forwards reverse zones.
- **Lease requests** are a `GET` for the lease list with the token in a header.
- **Errors are fixed text** without names, addresses or server responses.

## Limits

| What | Default |
| --- | --- |
| Lease list | Read at most once a minute, 4 MB and 10,000 leases |
| PTR lookups | 10 a second. Above that the result is `unavailable`. |
| PTR cache | 4,096 addresses, for the time the record allows and at most 14 minutes. "No name" is kept too. |
| After a failure | That source rests for 10 seconds |
| One `Resolve` | 3 seconds |

Everything is in memory only and gone within 15 minutes, even when nobody asks. A lease goes when it ends, and a PTR name when the address gets another holder. `Close` stops running lookups and forgets everything.

## Checks

```sh
go mod verify
go vet ./...
go test -race -count=1 ./...
```

The tests use documentation addresses, a simulated clock, and DNS and HTTPS servers on loopback. They record every request to show that nothing is written and nothing goes elsewhere.

The only dependency is `golang.org/x/net` (BSD 3-Clause), for reading DNS messages.

## Not covered yet

- Nothing has been tried against a real Technitium server. The lease format comes from its public API description.
- That description does not give the time zone of lease times.
- Leases for IPv6 need another `LeaseSource`. With Technitium alone, IPv6 addresses only have PTR names.
