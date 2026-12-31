# Mock read API

Serves synthetic responses for the [read API](../../contracts/api/README.md), so pages can be built before the backend exists. It accepts loopback addresses only, reads no live data and has no sign-in. Use it for development only.

From this directory, with Go 1.23 or later:

```sh
go run .
```

It listens on `http://127.0.0.1:8088`. Try it:

```sh
curl -s http://127.0.0.1:8088/api/v1/windows/query -H 'Content-Type: application/json' -d '{"range":{"from_utc":"2026-12-01T13:00:00Z","to_utc":"2026-12-01T14:00:00Z"},"bucket_seconds":300}'
```

The clock is fixed at `2026-12-01T14:00:20Z`, so the same request always gives the same answer. Use `-now live` for a moving clock.

There are no CORS headers. To test a page, serve it from the same origin with `-static ../../dashboard`.

## Scenarios

Choose one with `-scenario NAME`, or per request with the header `X-Mock-Scenario: NAME`.

| Scenario | Behavior |
| --- | --- |
| `healthy` | An admin with every detail feature on. The default. |
| `aggregate` | An admin on a site with detail switched off |
| `viewer` | A viewer. Detail gives `403`. |
| `signed-out` | `401` everywhere |
| `empty` | Nothing stored yet |
| `stale` | Data stopped three hours ago |
| `gaps` | Four minutes missing in every hour, and some detail lost |
| `large-counters` | Values above 2^53, and totals above 2^64 |
| `delayed` | `healthy`, after `-delay` (default 3 seconds) |
| `error` | `status` works, queries give `503` |
| `timeout` | `status` works, queries give `504` |
| `throttled` | `429` with `Retry-After` |
| `expired-cursor` | `healthy`, but the second page gives `410` |

A cursor ends after 10 minutes, or as soon as anything in its range passes its retention. To see the second case, run with `-now live` and page through a range that starts just inside the last 24 hours (flows) or 30 days (windows).

In the data, minutes 40 to 44 of each hour are a spike, and 03:00 to 03:19 UTC is idle. The same flows feed windows, rankings, flows and entities, so their totals agree.

## Checks

```sh
go test -count=1 ./...
```

Every response in the tests is checked against the specification. The tests also compare `contracts/api/examples.json` with the mock. After an intended change, rewrite it and review the diff:

```sh
go test -run TestExamples -update .
```

## Differences from a real service

- Access depends on the scenario, not on an account.
- One source, one-minute windows and at most nine flows a minute outside the spike.
- A minute expires as a whole, counted from its start. A real service counts from the end of each window and from each observation.
- Cursors are signed with a public key and are not tied to an account.
