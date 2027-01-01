# Authorized read service trial

Run only with synthetic data and disposable storage. The command defaults to loopback TLS. It registers [local sign-in](../auth/README.md) and the five [v1 read operations](../../contracts/api/README.md) under the same session middleware. With [two more flags](../alerts/README.md) it also serves the alert inbox. It does not serve the dashboard, register OIDC or enable exports or name resolution.

## Verify from api/

```sh
go mod verify
go vet ./...
go test -race -count=1 ./...
go test -count=1 -v ./read ./cmd/flowwatch-api
```

Ordinary tests use temporary local accounts and SQLite files, a loopback HTTP fixture, the checked-in OpenAPI examples and response validator. The HTTP fixture checks multipart requests and returns synthetic rows. Use the separate engine test to exercise actual SQL with Docker.

```sh
go test -tags=clickhouse -run '^TestDisposableClickHouse$' -count=1 -v ./read
```

This test starts the same pinned 25.8 image as the writer in a fresh container, mounts the repository log policy read-only, applies migrations, creates a restricted reader and inserts two synthetic rows. It checks an exact filtered sum, pagination and withdrawal. The test removes its container and anonymous volumes on cleanup. It cannot point at an existing service.

## Start an aggregate-only trial

In a disposable directory, prepare an existing [history database](../../services/summary/README.md) by ingesting only synthetic summary lines. Use one 32-character lowercase hexadecimal alias. Create a local test admin with the [account CLI](../auth/README.md) and a disposable certificate valid for the loopback IP. From `api/`, with `TRIAL` pointing to that directory, run

```sh
go run ./cmd/flowwatch-api -listen 127.0.0.1:8443 \
  -cert "$TRIAL/trial.crt" -key "$TRIAL/trial.key" \
  -accounts "$TRIAL/accounts.json" -history "$TRIAL/history.db" \
  -source 00000000000000000000000000000001 -summary-retention 24h
```

Match the alias and retention to the fixture. Use same-origin requests with the local session cookie. After sign-in, read `GET /api/v1/status` and send JSON bodies to the query endpoints. The readiness of a capability reflects configuration and permissions. Actual reads can still fail with 503 or time out with 504.

## Separate proxy and API containers for #26

Keep the accounts, history, source, timeout and TLS flags above. Package both `contracts/api` and its sibling `contracts/flow-v1`. Pass `-contracts` if the working directory changes. Replace the loopback listener with these options for an isolated lab.

```sh
-listen "$API_PRIVATE_IP:8443" -proxy "$PROXY_PRIVATE_IP" -origin https://trial.invalid:8443
```

Use literal RFC 1918 or IPv6 ULA addresses. Bracket IPv6 in endpoints with ports. Supply the proxy address alone to `-proxy`. The origin must match the browser's HTTPS origin exactly, including any non-default port and no trailing slash. Keep the API unpublished. The proxy must verify the API certificate against its lab CA and matching server name, preserve the browser Host (including port), Origin and Sec-Fetch-Site, and **overwrite** X-Forwarded-For with the single client IP. Other peers and forwarding chains receive 403. Without a configured proxy the loopback default ignores forwarding headers.

Probe through the proxy. A signed-out `GET /api/v1/status` returns 401. After a local test login, require 200 and check the aggregate totals. Suppress proxy access and error logs containing addresses, headers or bodies. Keep storage on a separate internal network that the proxy cannot join.

## Optional disposable detail

Only the exact pair `FLOWWATCH_FLOW_OUTPUT=on` and `FLOWWATCH_DETAIL_STORAGE=on` enables detail at startup. With either gate off, the API ignores detail options without opening any secret, CA or storage connection. Restart the API when changing switches. Follow the writer withdrawal procedure separately. Turning off reads does not delete data.

When both gates are on, add these flags, matching the whole-hour storage policy (2h to 24h).

```sh
-detail-url https://clickhouse:8443 -detail-ca /run/secrets/read-ca.pem -detail-retention 24h
```

Use `FLOWWATCH_READ_USER` for a disposable `flowwatch_read_flows` reader, the [log policy](../../storage/clickhouse/server/flowwatch.xml) and an exporter matching the summary alias. Mount a single-line password (up to 4096 bytes, optional final LF or CRLF) readable only by the service user. Set `FLOWWATCH_READ_PASSWORD_FILE` to its path. The existing `FLOWWATCH_READ_PASSWORD` is an alternative. Set exactly one variable and leave the other unset. Ambiguous or invalid inputs fail startup with a fixed error.

HTTPS trusts the supplied PEM roots and verifies the endpoint name. Each DNS connection must resolve to a private IP. A literal loopback IP can also use HTTPS or, for a local fixture only, HTTP without a CA. Use an explicit port and omit credentials, path and query from the URL. The client refuses redirects, ignores environment proxies and keeps query parameters in multipart POST fields. A valid configuration does not establish database availability. Check a detail query separately. An unavailable database must leave aggregate reads usable.

## Overview concurrency

After status, each overview starts three ranking queries (destination port, protocol and address), previous windows and current windows. One shared budget rejected the fifth request originally. Even five shared places allowed a stalled database to block summaries.

| Requests | Total admitted, including body reads | Active maximum |
| --- | ---: | ---: |
| Rankings, flows and entities | 6 | 3 |
| Status and windows | 4 | 1 |

These separate queues cover two simultaneous comparison bursts. At most four queries execute. Each retains its original deadline. A full queue returns 429 `too_many_requests` with `Retry-After: 1` before reading another body. The history handle still serializes reads, and sign-in throttling uses separate client and account limits.

`TestOverviewComparison` holds the database open, cancels a waiting read, fills all six detail places and checks status and windows from an independent session. Both overload paths are checked before releasing the requests and verifying all ten responses, including both sets of comparison totals.

## Behavior and limits

- Viewers see detail as `not_permitted` even when it is switched off. Admins see `disabled` by default. A query requires the corresponding permission before its body or storage is read and again before releasing the result.
- One source per process. The shorter configured or stored lifetime applies. Summary windows expire at their UTC end plus retention. The irreversible history cutoff still applies after an extension. The API checks history policy again after a window read and excludes expired windows before computing rows, buckets, totals and cursor membership.
- Detail requires a single verified row from the proposed #171 definer view `flowwatch.read_policy` before and after each data query. Expiry follows the UTC hour of observation. An explicit stored disable reports `disabled` with no detail lifetime. An unverified policy reports `unavailable` and refuses detail. Neither result means zero traffic. Independently authorized summary queries need no detail backend. The fourth column is a positive UInt64 policy revision. Before each storage operation the reader requires a verified local authorization revision. It matches the view revision on enabled probes and is checked again after final session authorization before releasing rows or available status. A missing, pending or unreadable local grant blocks transport. The command reads `detail.json` afresh from the absolute directory named by `FLOWWATCH_DETAIL_RECORD`. It requires a regular file of at most 1,024 bytes containing the [writer’s exact v1 JSON line](../../storage/clickhouse/README.md#the-detail-record) including the final newline. Mount the directory read-only so atomic record replacements are visible. Never mount an individual file or log the record. The API must be able to list the directory. On every verification, including immediately before response release, a failed listing or any entry named `withdrawn-` followed by exactly 13 decimal digits with a nonzero first digit blocks detail even if the grant still matches. Marker contents are never read. Only a verified `enabled` record matching the storage revision permits detail. The summary-only profile needs no record directory. Combined verification with #171 and the independently reviewed Compose wiring remains pending.
- History uses the collector window start, counts the whole duration and preserves zero rows and reported gaps. Detail coverage marks minutes containing at least one event before filtering. Empty minutes are unknown. This cannot measure partial loss within a minute. Freshness always describes summary history.
- The service accepts 16 KiB request bodies. The default timeout is five seconds. Ranges are bounded by v1. For this trial, narrow requests exceeding 100,000 returned history windows or 50,000 source events before filtering. Oversize results fail closed. Filters are typed SQL parameters. Sorting and exact aggregation happen in memory. The ranking calculations follow the [mock](../../mocks/api/query.go).
- Cursors authenticate the account, operation and normalized request. Up to 16 snapshots hold row fingerprints and coverage in memory for five minutes. Each page rereads the current store, excludes later arrivals and returns 410 if an original row disappears or changes. Restarting discards the signing key and invalidates outstanding cursors. Restart the query after expiry or an invalid cursor.
- No production deployment, ingestion changes, identity enrichment, performance claims or multi-instance session sharing are part of the trial.
