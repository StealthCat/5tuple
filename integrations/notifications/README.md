# Optional alert webhook

This library supports one administrator-approved HTTPS webhook per [alert evaluator](../../services/alerts/README.md). The zero dispatcher and `New(Policy{}, nil)` are off. Importing the package and constructing a dispatcher perform no I/O. Only an authorized call to `Try` on an enabled dispatcher can send. No application wiring or real destination is included.

## Preview safely

Call `Preview(transition)` on an enabled rule entering Active. This pure function needs no URL, credential or receiver. The executable example checks the result.

```json
{"event_id":"preview","time":"2026-12-01T12:01:00Z","severity":"warning","category":"stall"}
```

Only the four [permitted fields](../../docs/architecture/privacy.md) leave the evaluator. Actual attempts replace preview with a random 128-bit ID stable across retries. All supported activations use warning severity. Only stall, decode and volume are accepted. Raw flows, names, addresses, reasons, query strings, evidence, serials and incident numbers are excluded.

## Opt-in contract for a future service

1. Use trusted server policy. Require an authenticated administrator with the [notify capability](../../api/auth/README.md), owner approval, explicit Enabled, the activation cutoff EnabledAt, one Category and a positive Cooldown. Never bind Policy or Access to request data.
2. Provision Destination and Allowlist from protected configuration. Each allowlist entry maps an exact canonical HTTPS URL to a separately approved numeric address. Use a lowercase DNS hostname, implicit port 443 and a plain non-root path. Userinfo, queries, fragments, escapes and dot segments fail validation. Keep secrets out of paths and logs. Use a reviewed unicast address outside private, shared and local networks. Validate routing and enforce egress restrictions independently.
3. Call `New(policy, readCredential)`. The context-aware provider must read the current bearer token from a protected source and honor cancellation. Rotate there. A failed read or invalid token suppresses the event. Tokens are read per attempt and never stored by the dispatcher. Configured URLs, response contents and provider errors stay out of status.
4. For each activation call `Try(ctx, now, transition, currentEvaluator, access)` in serial order. Supply trusted UTC time, a fresh server decision for Admin, Notify and object scope (Permitted), and the earliest source expiry. Submit the original activation with the latest evaluator again at Status.Next or immediately on acknowledgement, maintenance, recovery or revocation. Suppressed events stay suppressed. Use one serialized owner per rule instance.
5. To turn off, cancel any in-flight context, wait for the call to return, invoke `Disable()`, discard pending inputs and revoke credentials. Do this also on endpoint, pin or policy changes. Losing authorization retires the dispatcher. Re-enable only with a newly approved instance and cutoff. Never replay previous events.

The transport copies the approved address and dials that numeric address on every attempt. DNS changes cannot redirect a retry. Host and TLS server name remain the approved hostname. TLS uses system trust and a minimum of TLS 1.2. No environment proxy, cookies or redirect handling. All 3xx responses fail. Changing DNS alone cannot rotate the pin. Retire the old dispatcher first.

## Status and limits

Status exposes state, attempt count and next retry time. States are disabled, ready, suppressed, retry, delivered, failed and expired. Older or completed serials return the latest status without resending. A newer activation supersedes the previous one. Cooldown starts at the first attempt. Successful 2xx responses finish delivery. Transport failures, 408, 429 and 5xx may retry after one then two seconds of caller time. Other responses fail immediately. Each call has a three-second timeout capped by remaining lifetime.

At most three attempts are allowed. The deadline is the earlier of source expiry and one hour from the event. Unknown retention blocks delivery. The dispatcher keeps scheduling metadata for one event and no payload. Retire pending work at expiry or withdrawal. A lost response can cause duplicates at the receiver, which should deduplicate by event ID.

**Runtime gaps** include the service caller, protected configuration and secret-store adapters, session and permission lookup, scheduler, in-flight cancellation on policy changes, durable replay protection and operator UI. The package has no automatic polling or cross-restart deduplication. No pilot setting activates it.

## Verification

Run from the repository root with Go installed.

```sh
go test -count=1 -cover ./integrations/notifications ./services/alerts
go test -run '^ExamplePreview$' -v ./integrations/notifications
go vet ./integrations/notifications
go test -race -count=1 ./integrations/notifications
```

The race check needs a compatible toolchain. Tests use a synthetic credential callback, documentation address and temporary loopback TLS server. A package-private test dialer accepts only the expected numeric target and connects solely to that listener. Tests add the mock certificate to an isolated trust pool and exercise the real request, TLS hostname verification, response and retry logic. No public DNS resolution, external receiver or real credentials are needed.
