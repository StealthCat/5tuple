# Pull request checks

[`ci.yml`](../../.github/workflows/ci.yml) runs on every pull request and on pushes to `main`. All tests use synthetic data. The workflow has read-only repository access and uses no secrets.

| Job | What must pass | Run it locally |
|---|---|---|
| `collector` | module verification, gofmt, vet, race tests | see below |
| `modules` | required race suites in `api`, `contracts/api`, `mocks/api`, `services/summary`, `integrations/identity` and `services/writer` | see nested Go modules and writer checks below |
| `image` | Linux image builds, is not root, and refuses to start without settings | `docker build -t flowwatch-ci .` |
| `contract` | summary v1 cases and real collector output | `go test ./...` and `go run .` in `contracts/summary-v1` |
| `flow-contract` | flow v1 module verification, vet, valid and rejected fixtures, and the checker on `valid.jsonl` | see below |
| `dashboard` | parser tests, contract cases, then browser tests in Chromium (Node 24) | `npm test` and `npm run test:browser` in `dashboard`; `node --test dashboard.test.cjs` in `contracts/summary-v1` |
| `lab` | black-box test of the Compose service | `python3 lab/run.py` |
| `ci` | every job above succeeded | |

For `collector`, from the repository root (the race detector needs a C compiler):

```bash
go mod verify && test -z "$(gofmt -l .)" && go vet ./... && go test -race -count=1 ./...
```

For `flow-contract`, from `contracts/flow-v1`. Root Go commands skip this separate module:

```bash
go mod verify && go vet ./... && go test -count=1 ./... && go run . valid.jsonl
```

The job also sends the checker a bad row and confirms that it reports only a fixed reason, never the input.

## Nested Go modules

Root Go commands stop at module boundaries. Each matrix entry has a separate job and runs from its own directory in a full checkout. Run the five suites below from the root with the Go version in the Dockerfile and a C compiler installed. The [writer check](#writer-and-clickhouse) also requires Docker.

```bash
set -e
export GOTOOLCHAIN=local GOFLAGS=-mod=readonly
for module in api contracts/api mocks/api services/summary integrations/identity; do
  (
    cd "$module"
    test -s go.mod
    test -s go.sum
    go mod download
    go mod verify
    go vet ./...
    go test -race -count=1 ./...
  )
done
```

- `api` tests role checks, simulated idle expiry, revocation, concurrent sign-out, the account command and the alert inbox. Its entry lists 19 mandatory passes. `TestLivePage` opens that page in Chromium. CI installs Node 24.24.0 and Playwright 1.63.0 for this entry only, and sets `ALERTS_BROWSER=1`. The loop above skips that one test. Run it with `cd api && ALERTS_BROWSER=1 go test -count=1 -run LivePage -v ./alerts`, with Playwright on `NODE_PATH`.
- `contracts/api` loads `openapi.json`, `examples.json` and the referenced `contracts/flow-v1/schema.json`. The suite checks example coverage, requests and rejected responses.
- `mocks/api` uses the local contract module. Tests cover scenario responses, access checks before parsing, paging, retention during paging and cursor restrictions.
- `services/summary` runs the history library and command tests against disposable SQLite databases. Keep `contracts/summary-v1/cases.json` in the checkout. No live collector, system service or persistent history is needed.
- `integrations/identity` uses a simulated clock, synthetic leases and loopback DNS and HTTPS servers. Allow local UDP and TCP sockets. No site configuration or credentials are needed.

CI adds `-json` to check actual test outcomes. Every test listed under `required` must pass. Any skipped test or package fails the job. Keep the corresponding list current when renaming tests. The log shows required names and outcome counts. Reproduce failures locally with synthetic inputs to see the full diagnostics. Bash pipefail also propagates build errors and race detector failures.

To exercise the failure path in a disposable checkout, create `contracts/api/ci_failure_test.go` containing the following code and rerun the contract suite. Expect a nonzero exit. Discard the copy without committing it.

```go
package contract

import "testing"

func TestCIFailure(t *testing.T) { t.Fatal("intentional synthetic failure") }
```

### Required history regressions

The `Go checks (services/summary)` job runs the full suite. These seven named passes must appear in the test stream.

| Required tests | Evidence |
|---|---|
| `TestContractCases` | Shared valid and rejected rows, including exact counters through storage |
| `TestDuplicatesConflictsAndSources` | Reordered replay, conflicting rows and source isolation |
| `TestExpiry`, `TestLongerRetentionRevivesNothing` | Expiry across restart and replay after a retention increase |
| `TestFullDisk` | Behavior at a simulated storage limit |
| `TestUnattendedCleanup`, `TestCleanupExample` | Cleanup with ingestion stopped and command recovery after a lock failure |

To check the gate locally without editing tests, run `go test -count=1 -json ./...` in `services/summary`. Feed the stream to the Python check in `ci.yml` with `REQUIRED` set to the seven names above. Expect exit 0. Repeat with `-skip '^TestFullDisk$'` to omit that test. Go can still succeed, but the checker must exit 1 and report the missing pass. An explicit skip event also fails the check.

### Required identity regressions

The `Go checks (integrations/identity)` job runs the full module suite. The following 12 cases must pass by name. A skip anywhere in the suite fails the job.

| Required tests | Evidence |
|---|---|
| `TestLeaseReassignment`, `TestStaleAndAmbiguousNames`, `TestDualStack` | Lease boundaries, conflicting labels and IPv4/IPv6 attribution |
| `TestUnavailableSources`, `TestCacheAndLimits`, `TestNothingIsKeptTooLong` | Source outages, cache limits and expiry |
| `TestReassignedDuringLookup`, `TestExpiredDuringLookup` | Ownership changes and expiry while a lookup is pending |
| `TestOffByDefault`, `TestDNSQueriesStayLocal`, `TestSourcesMustBePrivate`, `TestTechnitium` | Disabled behavior, local DNS, private endpoints and read-only lease requests |

To prove omission detection, use a disposable copy of `integrations/identity` and repeat the module check with `go test -count=1 -json -skip '^TestExpiredDuringLookup$' ./...`. Pipe the stream through the workflow's Python check with `REQUIRED` set to the identity list. Expect Go to exit 0 and the checker to exit 1 with `Missing passes: TestExpiredDuringLookup`. Keep raw events local.

### Writer and ClickHouse

`Go checks (services/writer)` is a mandatory matrix job. Use a disposable Linux Docker host and synthetic fixtures only. The tests launch temporary ClickHouse containers with 2 GiB limits, bind random ports on loopback and exercise database crashes and disk pressure. No site settings, existing database or credentials are needed.

From the repository root in Bash, with the same Go toolchain and C compiler as above:

```bash
set -euo pipefail
export GOTOOLCHAIN=local GOFLAGS=-mod=readonly
(cd storage/clickhouse && test -s go.mod && go mod verify && go vet ./...)
(
  cd services/writer
  test -s go.mod
  test -s go.sum
  go mod download
  go mod verify
  go vet ./...
  docker info >/dev/null
  image=$(sed -n 's/^const image = "\(.*\)"$/\1/p' integration_test.go)
  [[ "$image" =~ ^clickhouse/clickhouse-server:[0-9.]+@sha256:[a-f0-9]{64}$ ]]
  docker pull --quiet "$image"
  FLOWWATCH_INTEGRATION=1 go test -race -count=1 -parallel=2 -skip '^TestMeasure$' ./...
)
```

The writer tests use the embedded migrations from `storage/clickhouse`, the server configuration and shared flow v1 fixtures. CI pre-pulls the exact image digest in the test source and checks Docker start events for the disposable test containers. An unavailable daemon or zero matching starts fails the job. Test cleanup removes containers and volumes, with an additional cleanup step on the isolated runner.

The workflow checks the JSON stream from that same integration run. Its `services/writer` entry lists 58 mandatory passes.

| Cases | Coverage |
|---|---|
| 20 writer tests | Contract, disabled defaults, queue and deadline handling, discarded references, ambiguous inserts and gateway arguments |
| 18 input and listener tests | Split and interrupted rows, buffer clearing, deadlines, connection limits, backpressure, shutdown and socket policy |
| 2 Docker socket tests | `TestListenerProcess` and `TestSocketUsers` exercise the writer process and socket access across user identities |
| 6 database tests | Store, migration recovery, crash, disk pressure, outage through expiry and lost reply |
| 5 named `TestStore` children | Retention changes, cross-hour conflicts, interrupted maintenance, unverified exporters and default gateway behavior |
| 2 named `TestOutageThroughExpiry` children | Conflicting delivery before or during the outage |
| 3 connection tests | Idle connections, no replay after a lost response and maintenance across the idle limit |
| 2 privacy checks | `TestLogsOn` checks how the writer tests interpret effective ClickHouse log settings. `TestStore/nothing_private_is_logged` verifies that system logs are disabled and a synthetic marker stays out of container logs and server files. |

Only the optional `TestMeasure` benchmark is excluded. Any skip event fails CI. Keep raw test output local. To check omission detection in a disposable copy, add `-json` and change the exclusion to `-skip '^(TestMeasure|TestDiscardedEventsAreReleased)$'`. With the writer list in `REQUIRED`, the workflow checker must reject the missing pass even if Go succeeds. Removing the tail clear in either `writer.expire` or `writer.admit` must fail `TestDiscardedEventsAreReleased`.

## The lab is mandatory

The `lab` job always runs `lab/run.py`, so removing the lab fails CI. The lab exits 2 when a check is untested, and CI treats that as a failure too.

## Blocking merges

A failed check does not block merging by itself. An administrator must protect `main` and require the check named `ci`. It fails if any job fails, is cancelled or times out.

## Updating versions

- **Go:** CI reads the version from the `FROM golang:` line in the `Dockerfile`.
- **Actions:** pinned to full commit hashes with the release in a comment. Change both together.
- **Node and Playwright:** set in the `dashboard` job.
