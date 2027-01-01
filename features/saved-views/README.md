# Private saved investigations

The [read API](../../api/read/README.md) can serve private saved views in synthetic trials. The [dashboard panel](../../dashboard/features/saved-views/README.md) remains isolated pending shell registration.

Add `-saved-views` to a detail-enabled `flowwatch-api` trial. Without the flag, the route is absent even with detail reads enabled. With the flag, startup requires both existing detail switches and a valid detail configuration. The alert flags remain independent. The API uses one in-memory store for its single configured detail source. No new credentials, storage path or database queries are required.

## Host contract

Create one Store per site using New. Pass a fast, non-reentrant authorization function that obtains the stable site-scoped account ID and current read_detail decision from the protected session. Supply the shortest applicable source retention and absolute UTC expiry in Grant. Pass the [v1 queryFlows operation](../../contracts/api/README.md)'s CheckRequest method as the query validator. Pass nil for the ordinary system clock or a controlled clock for tests.

Send same-origin JSON commands to `POST /api/saved-views` with the signed-in session. Put the opaque id and filters only in the body. The protected mux applies origin checks and the route requires `read_detail`. Keep request bodies out of logs and disable shared caching. The handler checks before decoding and again after waiting for the body and store lock. An opaque 128-bit key does not confer access. Unknown, deleted, expired and other-owner keys all return an empty 404. At entry and after waiting, a lost session returns 401, unavailable account state returns 503 and a valid session without permission returns 403. Denials contain no view data. Responses carry Cache-Control no-store.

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

The API checks the live account on each action. A committed role change, disable, deletion or password reset by another administrator synchronously removes only the affected account’s views. Restoring permissions or signing in with the new credential cannot recover them. A failed reset preserves the views. Sign-out invalidates the session but leaves definitions available to the same owner on the next sign-in. The server checks expiry on access and sweeps idle entries every minute. Browser cancellation and local state cleanup await shell integration. Follow the [privacy policy](../../docs/architecture/privacy.md).

### Changing your own password

Both routes preserve your saved views when only the password changes.

- `POST /api/session/password` verifies the current password and renews the session that made the change.
- An administrator can also send `PATCH /api/accounts/{id}` for their own account without supplying the current password. This ends the current session. Sign in again with the new password to access the same views.

A denied delete leaves the original ID and definition intact, including when the session ends or account data becomes unavailable during the request.

### Trusted host recovery

The [account recovery command](../../api/auth/README.md) is a trusted host operation. It runs outside the API process and cannot invoke the in-memory revocation callback. Recovering an existing account while the API runs can leave that account’s saved views available to the new credential. Stop the API before host recovery and start it again before granting access. Restart clears **all** in-memory views for every owner.

## Synthetic checks

From the repository root with Go installed, run the following.

```sh
go test -count=1 -cover ./features/saved-views
go vet ./features/saved-views ./features/saved-views/testdata
go test -race -count=1 ./features/saved-views
```

From `api/`, run `go test -race -count=1 ./auth ./cmd/flowwatch-api -run 'TestPrivateRevocation|TestSavedViewRoutes|TestAlertRoutes'` to check registration with temporary accounts, synthetic history and the real contract validator.

The race check needs a compatible toolchain. The browser bridge in testdata accepts only its fixed synthetic cases and uses httptest requests and recorders. It opens no sockets and never creates a storage file. Its narrow fixture validator and synthetic identity are test doubles only.
