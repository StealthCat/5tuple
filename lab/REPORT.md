# Initial lab run, 2026-12-31

This report describes the pre-fix revision below. Review of [PR #60](https://github.com/StealthCat/FlowWatch/pull/60) resolved the interval question. Compose now requires all three settings explicitly, with `60s` recommended in `.env.example`. Use the latest Linux lab job on the PR for current results.

**Integration: FAIL, 43 of 45 checks passed.** Both failures have one cause, described below. The run used synthetic loopback traffic only, so it says nothing about real gateway hardware.

## Environment

- Commit tested: `1638ed0491adf822b8ee0fd3ef1997bd6f4e6de2` (this harness merged with `main` 6ea72fd)
- Cloud Linux VM, x86_64, kernel 6.18.44, 4 CPUs
- Python 3.13.18, Docker Engine 29.10.2, Compose 5.8.1

## Finding: a missing interval does not stop startup

The brief asks for fail-closed startup when settings are missing. `compose.yaml` has `${FLOWWATCH_INTERVAL:-60s}`, so the service starts with a 60-second window when the variable is unset or empty. The collector binary itself refuses both cases.

The previous default affected window length only. The listener address and allowed exporter were already mandatory.

To reproduce on the original commit, run with Docker running and UDP 2055 free, from the repository root. Expected: a nonzero exit. Actual: it keeps running until Ctrl-C.

```bash
env -u FLOWWATCH_INTERVAL FLOWWATCH_BIND=127.0.0.1 FLOWWATCH_EXPORTER=127.0.0.2 docker compose --env-file /dev/null -p flowwatch-lab-repro run --build --rm collector
```

No defects were found in decoding, windows, binding, privileges, logging, shutdown or restart.

## Results

| Run | Result |
| --- | --- |
| Compose `collector` service | 43 passed, 2 failed (above); no containers, volumes or networks left |
| Collector binary without Docker | 43 passed, 2 untested because they need a container |
| Harness self-tests | 11 of 11 passed. Includes the shared `contracts/summary-v1` cases and 9 stand-ins with one deliberate fault each, all caught |
| Compose run against the stand-in (`lab/stub/`) | 45 of 45 passed |
| Collector's own `go test ./...` | Passed |

## Deviation in the image build

The first Compose build failed at `go mod download` because this sandbox requires an outbound proxy with its own CA. The run above used a temporary copy of `compose.yaml` that changed only the `build:` settings (host network, proxy arguments, and a `golang:1.27.5` base with the CA added). The Dockerfile and all runtime settings were unchanged. The unmodified build still needs a run on a normal host.

## Reproduce

On a host with ordinary registry access:

```bash
python3 lab/run.py --report lab-report.json
```

Expect exit code 1 with the two interval failures until the finding is settled. Allow a few minutes for the first image build.
