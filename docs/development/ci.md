# Pull request checks

[`ci.yml`](../../.github/workflows/ci.yml) runs on every pull request and on pushes to `main`. All tests use synthetic data. The workflow has read-only repository access and uses no secrets.

| Job | What must pass | Run it locally |
|---|---|---|
| `collector` | module verification, gofmt, vet, race tests | see below |
| `image` | Linux image builds, is not root, and refuses to start without settings | `docker build -t flowwatch-ci .` |
| `contract` | summary v1 cases and real collector output | `go test ./...` and `go run .` in `contracts/summary-v1` |
| `dashboard` | parser tests, contract cases, then browser tests in Chromium (Node 24) | `npm test` and `npm run test:browser` in `dashboard`; `node --test dashboard.test.cjs` in `contracts/summary-v1` |
| `lab` | black-box test of the Compose service | `python3 lab/run.py` |
| `ci` | every job above succeeded | |

For `collector`, from the repository root (the race detector needs a C compiler):

```bash
go mod verify && test -z "$(gofmt -l .)" && go vet ./... && go test -race -count=1 ./...
```

## The lab is waiting for its code

The `lab` job looks for `lab/run.py` first. While that file is missing, the job passes with a "not run" notice, so **a green `lab` does not yet mean the lab ran**. It starts running once the file lands. Then remove the lookup, so that deleting the lab fails the job.

The lab exits 2 when a check is untested. CI treats that as a failure.

## Blocking merges

A failed check does not block merging by itself. An administrator must protect `main` and require the check named `ci`. It fails if any job fails, is cancelled or times out.

## Updating versions

- **Go:** CI reads the version from the `FROM golang:` line in the `Dockerfile`.
- **Actions:** pinned to full commit hashes with the release in a comment. Change both together.
- **Node and Playwright:** set in the `dashboard` job.
