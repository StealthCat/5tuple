# Optional notification mock

This package only exercises a local test receiver. It has no production endpoint, real token input, account route, scheduled worker or durable queue. Importing it starts nothing. The zero dispatcher and `New(Policy{}, nil, nil)` stay disabled. No pilot setting enables delivery.

## Preview without delivery

Call `notifications.Preview(transition)` on an enabled [alert rule](../../services/alerts/README.md) entering Active. It returns JSON without creating a receiver, consulting credentials or making a request. The executable example in notifications_test.go checks this output.

```json
{"event_id":"preview","time":"2026-12-01T12:01:00Z","severity":"warning","category":"stall"}
```

The [privacy policy](../../docs/architecture/privacy.md) permits these four fields. Mock delivery replaces preview with a random 128-bit opaque ID. The ID is stable across attempts. All supported activations use warning severity. The only categories are stall, decode and volume. Raw flows, names, addresses, reasons, query strings, evidence, serials and incident numbers are excluded.

## Exercise a local receiver

See `setup` and `TestPreviewRedactionRotationAndDedup` in notifications_test.go for a runnable synthetic example.

1. Create a mock with `NewMock(handler)` and defer its Close. This starts a temporary loopback TLS listener. Use one dispatcher per source and evaluator instance. Serialize all calls.
2. Explicitly enable a trusted administrator policy with Admin, Notify, EnabledAt, one approved Category and a positive Cooldown. Set Destination to the exact mock URL and include that URL in Allowlist. No other URL can be used, even if listed. The transport verifies the mock certificate and hostname with TLS 1.2 or later and has no proxy or redirect handling. It ignores response bodies.
3. Supply a callback returning a synthetic generation number. Each attempt reads it anew. Increment it to simulate replacement or return zero to withdraw it. Only a generated dummy bearer value enters the header. Never supply actual credentials. A future live integration would require a protected store, server-side [authorization](../../api/auth/README.md) and separate approval.
4. For each activation call `Try(ctx, now, transition, currentEvaluator, access)` in serial order. Use trusted UTC time and a fresh scope and retention decision on every call. The booleans represent simulated server decisions. Never bind them to user input. Submit the original activation with the latest evaluator again at Status.Next or immediately when acknowledgement, maintenance, recovery or access changes. Suppression is final for that activation.
5. To turn delivery off, cancel an outstanding request through its context, wait for it to return, call `Disable()` and close the mock. Discard pending inputs. Revoked access retires the dispatcher. Create a new dispatcher with a fresh enable time for a new approval. Never replay historical transitions.

## Status and limits

Status exposes only state, attempt count and next retry time. States are disabled, ready, suppressed, retry, delivered, failed and expired. Older or completed serials return the latest status without resending. One newer activation supersedes the previous one. Cooldown starts with the first attempt and blocks new activations inside the interval. Successful 2xx responses finish delivery. Transport failure, 408, 429 or 5xx may retry after one then two seconds of caller time. Other responses, including redirects, fail immediately. Each attempt is limited to three seconds or the remaining lifetime, whichever is shorter.

There are at most three attempts. The deadline is the earlier of the source expiry and one hour from the event, and cannot be extended by retrying. Unknown retention blocks delivery. The dispatcher keeps scheduling metadata for one event and no payload. The owner must retire pending work at expiry or withdrawal. There is no automatic polling or cross-restart deduplication. A lost response can cause duplicates at the receiver, which should deduplicate by event ID.

## Verify from the repository root

```sh
go test -count=1 -cover ./integrations/notifications ./services/alerts
go test -run '^ExamplePreview$' -v ./integrations/notifications
go vet ./integrations/notifications
go test -race -count=1 ./integrations/notifications
```

The race check needs a compatible toolchain. Tests use synthetic transitions, local TLS and simulated time. No external receiver or secret is required.
