# Private saved investigations

This is a feature-local handler and an [isolated dashboard panel](../../dashboard/features/saved-views/README.md). No API path, session hook, storage location, shell route or shared runner entry is registered.

## Host contract

Create one Store per site using New. Pass a fast, non-reentrant authorization function that obtains the stable site-scoped account ID and current read_detail decision from the protected session. Supply the shortest applicable source retention and absolute UTC expiry in Grant. Pass the [v1 queryFlows operation](../../contracts/api/README.md)'s CheckRequest method as the query validator. Pass nil for the ordinary system clock or a controlled clock for tests.

The future host must use authenticated, same-origin, CSRF-protected JSON POST requests with no query string, no request body logging and no shared caching. Recheck owner and scope on every action. The handler checks before decoding and again after waiting for the body and store lock. An opaque 128-bit key does not confer access. Unknown, deleted, expired and other-owner keys all return an empty 404. Missing permission returns an empty 403. Responses carry Cache-Control no-store.

| Action | Body fields besides action | Result |
| --- | --- | --- |
| list | None | Owner's id, name and expires values only |
| save | view | New summary and 201 |
| get | id | Definition for the current owner or 409 for incompatible data |
| rename | id, name | Updated summary with original expiry |
| delete | id | Empty 204 |

A version 1 definition includes a name, 1–1440 minutes, end_utc (null for rolling), optional v1 filter and a nonempty ordered set of columns. Reset only affects the working investigation. No rows, DNS enrichment, account tokens or query results are stored. Names are private labels. Avoid sensitive names.

## Lifetime

The bounded store holds up to 50 views per owner and 1000 per process in memory. Links survive a page reload in the same authorized scope. Restarting the service loses them. No disk persistence is proposed. Rolling definitions expire within one source retention period of creation. Fixed definitions expire when the oldest minute leaves retention. An earlier source deadline wins. A shorter policy can reduce the deadline and rename cannot extend it.

Call Revoke on permission withdrawal or account deletion and Purge on the host's expiry schedule, including idle periods. Every operation also purges expired entries. The host must cancel pending work, invalidate sessions and clear browser state at logout. These hooks await integration. Follow the [privacy policy](../../docs/architecture/privacy.md).

## Synthetic checks

From the repository root with Go installed, run the following.

```sh
go test -count=1 -cover ./features/saved-views
go vet ./features/saved-views ./features/saved-views/testdata
go test -race -count=1 ./features/saved-views
```

The race check needs a compatible toolchain. The browser bridge in testdata accepts only its fixed synthetic cases and uses httptest requests and recorders. It opens no sockets and never creates a storage file. Its narrow fixture validator and synthetic identity are test doubles only.
