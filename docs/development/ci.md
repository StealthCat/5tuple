# Pull request checks

[`ci.yml`](../../.github/workflows/ci.yml) runs on every pull request and on pushes to `main`. All tests use synthetic data. The workflow has read-only repository access and uses no secrets.

| Job | What must pass | Run it locally |
|---|---|---|
| `collector` | module verification, gofmt, vet, race tests | see below |
| `modules` | required race suites in `api`, `contracts/api` and `mocks/api` | see nested Go modules below |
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

Root Go commands stop at module boundaries. Each matrix entry has a separate job and runs from its own directory in a full checkout. Run the same suites from the root with the Go version in the Dockerfile and a C compiler installed.

```bash
set -e
export GOTOOLCHAIN=local GOFLAGS=-mod=readonly
for module in api contracts/api mocks/api; do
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

- `api` tests role checks, simulated idle expiry, revocation, concurrent sign-out and the account command.
- `contracts/api` loads `openapi.json`, `examples.json` and the referenced `contracts/flow-v1/schema.json`. The suite checks example coverage, requests and rejected responses.
- `mocks/api` uses the local contract module. Tests cover scenario responses, access checks before parsing, paging, retention during paging and cursor restrictions.

CI adds `-json` to check actual test outcomes. Every test listed under `required` must pass. Any skipped test or package fails the job. Keep the corresponding list current when renaming tests. The log shows required names and outcome counts. Reproduce failures locally with synthetic inputs to see the full diagnostics. Bash pipefail also propagates build errors and race detector failures.

To exercise the failure path in a disposable checkout, create `contracts/api/ci_failure_test.go` containing the following code and rerun the contract suite. Expect a nonzero exit. Discard the copy without committing it.

```go
package contract

import "testing"

func TestCIFailure(t *testing.T) { t.Fatal("intentional synthetic failure") }
```

History coverage is pending [#70](https://github.com/StealthCat/FlowWatch/pull/70). Once it lands, add `services/summary` as a mandatory matrix entry and include it in the loop above. Run against `contracts/summary-v1/cases.json` and disposable test databases. Require fixture, replay, restart expiry, disk-full and unattended cleanup cases before closing [#69](https://github.com/StealthCat/FlowWatch/issues/69).

## The lab is mandatory

The `lab` job always runs `lab/run.py`, so removing the lab fails CI. The lab exits 2 when a check is untested, and CI treats that as a failure too.

## Blocking merges

A failed check does not block merging by itself. An administrator must protect `main` and require the check named `ci`. It fails if any job fails, is cancelled or times out.

## Updating versions

- **Go:** CI reads the version from the `FROM golang:` line in the `Dockerfile`.
- **Actions:** pinned to full commit hashes with the release in a comment. Change both together.
- **Node and Playwright:** set in the `dashboard` job.
