# Local sign-in

Go package for sign-in, sessions and role checks in the live FlowWatch API. It follows the limits in [privacy boundaries](../../docs/architecture/privacy.md). The offline file viewer does not use it and needs no account.

There is no server here yet. The API entry point is part of #24.

## Create and recover admins

There are no default credentials. Nobody can sign in until the first admin is created on the host. Run this from `api/`, as the user the service runs as:

```sh
go run ./auth/cmd/flowwatch-accounts bootstrap -file /path/to/accounts.json -name NAME
```

It asks for a password of 15 to 128 characters. It refuses to run if accounts exist.

To get back in after losing access, use `recover` with the same flags. It sets a new password, enables the account, makes it an admin and ends its sessions. It creates the account if the name is new. A running service picks the change up at once. Anyone who can write the accounts file can do this, so protect the host account.

## Use it in a service

```go
service, err := auth.New(auth.Config{
	Accounts: auth.OpenAccounts(path),
	Origin:   "https://flowwatch.example",
	Log:      auditLogger,
})
mux := http.NewServeMux()
service.Register(mux)
mux.Handle("GET /api/summary", service.Require(auth.ReadSummary, summaryHandler))
handler := service.Protect(mux)
```

- `Protect` wraps the whole API. `Require` wraps every private route.
- Call `service.Allowed` again before returning slow or queued work, because the session may have ended meanwhile.
- `Origin` must be the exact `https` address people open.

## Roles

| Permission | Viewer | Admin |
| --- | --- | --- |
| `read_summary` | yes | yes |
| `manage_accounts` | no | yes |
| `read_detail`, `read_sources`, `export`, `notify` | no | only if listed in `Config.Enabled` |

Each of the last four stays off until the service lists it. The service must check the feature's own conditions first, such as both detail switches. Unknown permissions are always denied.

## Routes

Bodies are JSON, at most 4 KB. Errors are `{"error":"code"}` and never repeat input.

| Route | Who | Body |
| --- | --- | --- |
| `POST /api/session` | anyone | `name`, `password` |
| `GET /api/session` | signed in | |
| `DELETE /api/session` | anyone | |
| `POST /api/session/password` | signed in | `current`, `new` |
| `GET /api/accounts` | admin | |
| `POST /api/accounts` | admin | `name`, `password`, `role` |
| `PATCH /api/accounts/{id}` | admin | any of `role`, `disabled`, `password` |
| `DELETE /api/accounts/{id}` | admin | |

A missing or ended session gets 401, a missing permission 403 and an unreadable accounts file 503. The last enabled admin cannot be removed, disabled or demoted.

## Behavior to know about

- **Sessions** end after 30 idle minutes or 12 hours. Automatic page refreshes count as activity. They also end on sign-out, and when the account's role, password or disabled state changes.
- **Restart** signs everyone out, because sessions are kept in memory only. Run one service process.
- **Throttling** starts after five failed attempts on a name: a one-minute wait that doubles up to 15 minutes. All names together get 30 attempts a minute. Someone who can reach the sign-in page can therefore delay sign-in for others, but not end existing sessions. `recover` does not clear a wait; a restart does.
- **Storage** is one JSON file holding names, roles and argon2id password hashes. It must be readable by its owner only, or the service denies all access. Windows permissions are not checked. A `.lock` file sits next to it. Exclude both from backups.
- **Audit events** go to `Config.Log` with opaque account IDs. They hold no names, addresses or input. The operator must delete them within 7 days.

## Proxy and TLS

- Browsers must reach the service over HTTPS. The cookie is `Secure` and is not sent over plain HTTP.
- The service itself speaks whatever the entry point gives it. If a proxy ends TLS, keep the link between them on loopback or a private network.
- Forwarding headers are ignored. Client addresses are neither used nor logged.
- Cross-origin changes are refused using the browser's `Sec-Fetch-Site` and `Origin` headers, with a `SameSite=Strict` cookie as a second layer. The proxy must pass those headers through.

## Checks

From `api/`, with Go 1.26 or later:

```sh
go mod verify
go vet ./...
go test -race -count=1 ./...
```

Tests use made-up accounts, temporary files and a simulated clock.
