# Read API v1

[openapi.json](openapi.json) (OpenAPI 3.1) defines the read-only queries of the private live service. [examples.json](examples.json) holds synthetic requests and responses. There is no service yet: the backend is #24. Build pages against the [mock](../../mocks/api/README.md).

The offline viewer does not use this API.

| Operation | Permission | Longest range | Answers |
| --- | --- | --- | --- |
| `GET /api/v1/status` | `read_summary` | | What can this account use, and is the data fresh? |
| `POST /api/v1/windows/query` | `read_summary` | 30 days | Summary v1 counts over time |
| `POST /api/v1/rankings/query` | `read_detail` | 24 hours | Top addresses, ports, protocols, interfaces or VLANs |
| `POST /api/v1/flows/query` | `read_detail` | 24 hours | Individual flows, with filters |
| `POST /api/v1/entities/query` | `read_detail` | 24 hours | One address over time, with its name if known |

Queries use `POST` with a JSON body because the [privacy policy](../../docs/architecture/privacy.md) keeps addresses and searches out of URLs. They change nothing.

## Validate

From this directory, with Go 1.23 or later:

```sh
go test -count=1 ./...
```

This checks every example against the specification, and checks that broken responses and requests are refused. Services can import this package and call `CheckRequest` and `CheckResponse` in their own tests.

## Rules a schema cannot express

**Access**
- Check the permission before reading the body or any data, and again before sending a slow result. Permission names match the sign-in service (#19).
- `403` never says whether the role or a switched-off feature was the reason. For the same reason, `status` tells a viewer `not_permitted` for every detail feature.
- `status` describes what a page can show. It grants nothing.
- Every response has `Cache-Control: no-store`. Errors hold a fixed code and never repeat input.

**Aggregate-only sites**
- `status` and windows work fully. An admin sees detail features as `disabled`, and those queries return `403`.

**Time**
- All times are UTC. A range includes `from_utc` and excludes `to_utc`.
- A collector window belongs to the range and bucket holding its start, and is counted whole. Adjacent ranges never count it twice.
- For relative ranges, start from `now_utc` in `status`, not the browser clock.

**Zero, missing and failed**

| Situation | Response |
| --- | --- |
| Collector ran, no traffic | `200`, rows of zeros, coverage `complete` |
| Part of the range has no data | `200`, coverage `partial`, with gaps |
| Nothing stored for the range | `200`, no rows, coverage `none` |
| Data has stopped arriving | `200`, freshness `stale` |
| Store failed, or too slow | `503` or `504` |

- Draw gaps as unknown, never as zero. `detail_loss` means that some flows were dropped; it has no gap entry because the time is not known.
- Freshness describes stored data, not the health of the gateway.
- A `source_id` that is not configured gives coverage `none`, not an error, and says nothing more.

**Counters**
- Counters are exact decimal strings. Sums can exceed 2^64. Use BigInt.
- `bytes` and `packets` add only `bytes_delta` and `packets_delta`. `reported_records` says how many records had the field. If none did, `value` is `null`.
- Values are as observed. Never multiply by a sampling rate, and label sampled data.
- For a rate, divide by `covered_seconds`. Octets in the windows are not bandwidth.

**Filters**
- Values within one key are alternatives. Different keys must all match.
- A flow with a missing, unknown or unsupported field never matches that key. VLAN 0 and port 0 are real values.
- Addresses are literals or CIDR prefixes without host bits: `192.0.2.0/24`, not `192.0.2.1/24`. No zones and no IPv4-mapped IPv6. Compare parsed addresses, not text.

**Cursors**
- A cursor is opaque and tied to the account, the operation and every other field of the request. Changing any of them gives `400 invalid_cursor`.
- Pages come from one snapshot, so new flows do not shift them. An old cursor gives `410 cursor_expired`: start again without it.
- A snapshot only holds back new arrivals. Expiry follows the current clock: data that expires or is withdrawn while paging must disappear at once.
- The service may answer `410 cursor_expired` when a snapshot loses data that way. A range that starts right at the retention limit can hit this within a minute, so start a little later if you need several pages.

**Exports**
- There is no export operation, and results must not be offered as a download. The `export` capability is for the later, separately approved report feature.

**Names**
- Treat names as untrusted text. A name applies only during its validity period. On `conflict`, show the address.

## Changing it

Within v1, only add optional request fields and new operations. Response objects are closed, so a new response field, enum value or error code needs v2, or a coordinated change before the first release.
