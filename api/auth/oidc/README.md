# Optional organization sign-in

This package verifies an authorization code and gives the host a short-lived, server-side grant. It is disabled by default. No service entry point registers it yet. The only session adapter here is a test double. The [offline demo](../../../dashboard/account/oidc/index.html) uses synthetic scenarios and cannot authenticate anyone.

## Reproduce with a local provider

From `api/`, use the repository Go version and a race-capable toolchain.

```sh
go mod download
go mod verify
go vet ./...
go test -race -count=1 -v ./...
```

The tests generate a key and client credential in memory, inspect the authorization redirect and simulate the provider's browser response. A loopback TLS server checks client authentication, callback URI and S256 verifier, exchanges the code and serves the public signing key. No provider account, DNS setup or live configuration is needed.

From `dashboard/` with [Playwright and Chromium installed](../../../dashboard/README.md), run `node account/oidc/tests/browser.js`. Pass `--update` only to replace the four preview images. The standalone scenario test is separate from the shared dashboard runner.

| Scenario | Desktop | Phone |
| --- | --- | --- |
| Sign-in options | [Light](../../../dashboard/account/oidc/screenshots/options-1440.png) | [Dark](../../../dashboard/account/oidc/screenshots/options-360.png) |
| Service unavailable | [Light](../../../dashboard/account/oidc/screenshots/outage-1440.png) | [Dark](../../../dashboard/account/oidc/screenshots/outage-360.png) |

## Configuration contract for the service owner

Keep [local sign-in and host recovery](../README.md) available independently. Register local routes even if optional configuration fails. The following example uses reserved names and assumes that the host supplies a server-only credential and session adapter.

```go
const issuer = "https://issuer.invalid"
cfg := oidc.Config{
    Enabled: true,
    Origin: "https://dashboard.invalid",
    Issuer: issuer,
    AuthorizationURL: issuer + "/authorize",
    TokenURL: issuer + "/token",
    JWKSURL: issuer + "/keys",
    ClientID: "dashboard",
    ClientSecret: secretFromHost,
    Mappings: []oidc.Mapping{
        {Identity: oidc.Identity{Issuer: issuer, Subject: "sample-subject"}, Role: auth.Viewer},
    },
}
client, err := oidc.New(cfg, issueSession)
if err == nil {
    client.Register(mux)
}
```

- Pin one exact HTTPS issuer and explicit endpoints on its host and port. No discovery or HTTP redirects are followed. Use a confidential client with HTTP Basic client authentication, S256 PKCE and RS256 ID tokens with one audience. Register only `https://dashboard.invalid/api/oidc/callback` for this example. Store the credential outside source, browser code and logs.
- The service must receive TLS requests with the configured Host. Start with a same-origin form POST to `/api/oidc/start`. The provider returns a top-level GET to the fixed callback. A five-minute, single-use state binds a server-held nonce and verifier to a separate Secure, HttpOnly, SameSite=Lax browser cookie. Only the latest attempt per browser has the matching cookie. The 512 pending slots are process-local. Use one process for this trial.
- Success goes to `/` and callback failure goes to `/account/?signin=failed`. Supply a local sign-in page there before integration. Suppress callback query strings, headers, credentials and provider responses in service and proxy logs. Never serialize the config or send provider tokens to the dashboard.
- Map the exact case-sensitive issuer and subject pair. No local username, email or group grants access. Unlisted pairs are denied. List an admin explicitly only when needed. Duplicate or invalid rows reject the complete update and leave the previous policy intact. Check the error from `ReplaceMappings`. Passing an empty list revokes all grants. Changing a role requires a fresh sign-in, even after a previous mapping is restored.
- The future `Issue` adapter must check `Grant.Current()`, rotate the host session, bind the grant in memory in a separate external namespace and return an error without committing a session on failure. Leave response writing to the callback. Use the existing protected session, idle and absolute deadlines, revocation, audit and permission checks. Recheck the grant at every decision and again before completing slow work. A mapped admin still needs each gated capability enabled. The ID token expiry is an additional ceiling. No refresh tokens are retained.
- Host logout must invalidate the FlowWatch session. It does not sign out of the provider. Provider-side revocation is not polled. Local policy removal can invalidate the grant sooner. The mock tests cover grant invalidation and simulated logout, not a deployed session bridge or provider logout.

Client references include [go-oidc](https://pkg.go.dev/github.com/coreos/go-oidc/v3/oidc) and [Go OAuth2](https://pkg.go.dev/golang.org/x/oauth2).
