# Authorized read service trial

Run only with synthetic data and disposable storage. The command binds one loopback IP over TLS. It registers [local sign-in](../auth/README.md) and the five [v1 read operations](../../contracts/api/README.md) under the same session middleware. It does not serve the dashboard, register OIDC or enable exports or name resolution.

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

To opt into detail for a private test, supply `-detail-url` with an HTTP loopback IP and port only, and `-detail-retention` with the configured whole-hour policy (2h to 24h). Supply temporary `FLOWWATCH_READ_USER` and `FLOWWATCH_READ_PASSWORD` values to the server process only. Use a disposable reader with the `flowwatch_read_flows` role, the [log policy](../../storage/clickhouse/server/flowwatch.xml) and an exporter matching the summary alias. Never use an existing installation. Values travel in multipart POST fields and credentials in HTTP Basic on loopback. No proxy, redirect, query URL or upstream diagnostic is used.

## Behavior and limits

- Viewers see detail as `not_permitted` even when it is switched off. Admins see `disabled` by default. A query requires the corresponding permission before its body or storage is read and again before releasing the result.
- One source per process. Status retention values are configuration declarations. Update them with the fixture policy. History and the `live_flows` view enforce withdrawal and expiry at read time.
- History uses the collector window start, counts the whole duration and preserves zero rows and reported gaps. Detail coverage marks minutes containing at least one event before filtering. Empty minutes are unknown. This cannot measure partial loss within a minute. Freshness always describes summary history.
- The service accepts 16 KiB request bodies and four concurrent queries. The default timeout is five seconds. Ranges are bounded by v1. For this trial, narrow requests exceeding 100,000 returned history windows or 50,000 source events before filtering. Oversize results fail closed. Filters are typed SQL parameters. Sorting and exact aggregation happen in memory. The ranking calculations follow the [mock](../../mocks/api/query.go).
- Cursors authenticate the account, operation and normalized request. Up to 16 snapshots hold row fingerprints and coverage in memory for five minutes. Each page rereads the current store, excludes later arrivals and returns 410 if an original row disappears or changes. Restarting discards the signing key and invalidates outstanding cursors. Restart the query after expiry or an invalid cursor.
- No production deployment, ingestion changes, identity enrichment, performance claims or multi-instance session sharing are part of the trial.
