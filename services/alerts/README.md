# Aggregate alert rules

This Go package evaluates synthetic aggregate observations locally. It has no notification client, background tasks, endpoint, storage, wall clock or delivery hook. Nothing starts automatically. A policy must explicitly enable evaluation. The output is a state change for a future consumer such as #40. Delivery stays out of scope.

## Evaluate a source

Use one evaluator per source and policy revision. Serialize calls in UTC event order. Start at the beginning of the first expected interval or at the time monitoring begins. A policy change starts a new instance. Validate the policy with `New` before processing observations.

```go
start := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
rule, err := alerts.New(alerts.Policy{
    Kind: alerts.Stall, Enabled: true, Threshold: 180, Clear: 0,
    Hold: time.Minute, Cooldown: 5 * time.Minute,
}, start)
if err != nil { return err }
pending := rule.Tick(start.Add(3 * time.Minute))
active := rule.Tick(start.Add(4 * time.Minute))
ack := rule.Acknowledge(start.Add(5 * time.Minute), active.Incident)
recovered := rule.Observe(alerts.Window{End: start.Add(6 * time.Minute), Seconds: 60})
```

For [summary history](../summary/README.md), project validated windows from one source, oldest first. Use `End` and the measured `Seconds`, including a fractional final interval. Map `datagrams`, `rejected`, `invalid`, `missing_template` and `records` by name from `summary.Fields`. Set `Unreliable` for contradictory or overlapping evidence. Never fill a gap with a zero window. Keep unknown data out of the model. Only the scalar counters needed here enter the evaluator.

For a stall rule, advance `Tick` independently of arrivals. Process available windows before ticking through the same instant. Tick only through a watermark where input is expected to be complete. Allow for ingestion delay before advancing that watermark. A delayed observation older than the clock cannot prove current recovery. Equal or older window ends are deduplicated, first accepted observation wins. Repeated ticks and acknowledgments return no new transition.

## Rule evidence

| Kind | Measurement and prerequisites | Recovery |
| --- | --- | --- |
| Stall | Elapsed seconds since the newest window, startup or maintenance exit. Count silence beyond Threshold toward Hold. A sparse tick can cross both limits. | A new window resets age to zero, including a valid idle window. Silence alone cannot resolve a stall. |
| Decode | Fraction of accepted datagrams with decode problems, (invalid + missing template) / (datagrams − rejected). The collector classifies a datagram in at most one error category. An empty denominator suppresses evaluation. | A reliable window at or below Clear. |
| Volume | Observed records per measured second divided by the median of the last History comparable positive rates. Require 3–1440 prior windows, a threshold above 1 and a nonzero sampling epoch. | A comparable multiple at or below Clear. |

**Sampling epoch** is an opaque generation supplied by the caller from verified [sampling evidence](../../contracts/flow-v1/README.md). Use zero when scope, settings or comparability are unknown. Change epoch on a sampling change or loss of continuity. The [summary sampling count](../../docs/summary-v1.md) alone cannot establish this. With summary-only evidence leave volume suppressed. Never scale up sampled counts or describe records/s as bandwidth.

Volume warms up using consecutive reliable windows. Unknown or changed sampling, zero records, incomplete decoding, no accepted datagrams, unreliable counters or interrupted coverage invalidate the old baseline. A changed epoch can seed a new baseline immediately. Once warm, only below-threshold observations in the resolved state update the bounded median. Spikes cannot train it upward. After invalidation even an open incident requires a fresh baseline before evaluating recovery.

## State and replay

- **Disabled** ignores input. **Resolved** is also the initial armed state. Inspect `Reason` to distinguish waiting, cooldown or suppression from a healthy observation.
- **Pending** requires uninterrupted measurements at or above Threshold. Decode and volume accumulate measured duration, clipping overlaps and time inside cooldown. A gap or overlap of at least one second breaks continuity and excludes the boundary window. A drop below Threshold or suppression cancels pending without starting cooldown.
- **Active** begins once Hold is met. A single long window may suffice. **Acknowledged** preserves the incident and requires its current incident number. Values between Clear and Threshold keep either state open. Suppression cannot prove recovery.
- Recovery enters **Resolved** and starts Cooldown. A window ending at cooldown expiry contributes no eligible time. Use `SetQuiet` for planned intervals. It clears baseline and pending progress, preserves open incidents and restarts the silence clock on exit.
- Every phase change returns a value snapshot with event time, serial, incident, reason, policy, evidence and cooldown deadline. No phase change returns nil. The latest reason remains available on the evaluator. Evidence value units follow the rule table. A suppression reason takes precedence over a zero-valued field.
- For restarts, atomically checkpoint the exported evaluator and input position alongside recorded transitions. JSON round trips preserve the clock, history, counters and phase. Restore only trusted state for the same source and unchanged policy. Deduplicate by source, policy instance and transition serial. Retain checkpoints and evidence no longer than their inputs under the [privacy policy](../../docs/architecture/privacy.md). Integrating durable storage, access control and scheduling is left to the caller.

## Reproduce

Run these commands from the repository root with Go installed.

```sh
go test -count=1 -v -cover ./services/alerts
go vet ./services/alerts
go test -race -count=1 ./services/alerts
```

[Replay fixtures](testdata/incidents.json) use seconds from a fixed UTC origin. Each scenario runs twice from scratch and once with a JSON restart before every event. The suite compares every transition, checks the expected phase at each step and rejects duplicate emissions. It also checks fractional windows, stale acknowledgments, cooldown boundaries, idle recovery and bounded history. An import allowlist keeps network, process and file clients out of the runtime package. Race testing needs a race-enabled Go toolchain.
