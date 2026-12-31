# Lab run report, 2026-12-31

**Integration with the FlowWatch collector: UNTESTED.** `main` (191e247) has no collector or Compose file. The results below show only that the lab harness works. They say nothing about the collector or any gateway hardware.

## Environment

- Harness commit: `c790ec410a87444084bc0107b428585741801c53`
- Cloud Linux VM, x86_64, kernel 6.18.44, 4 CPUs
- Python 3.13.18, Docker Engine 29.10.2, Compose 5.8.1
- Loopback traffic only

## Results

| Run | Result |
| --- | --- |
| Harness self-tests | 10 of 10 passed. Includes 9 stand-ins with one deliberate fault each, all caught |
| Compose run against the stand-in (`lab/stub/`) | 45 of 45 checks passed; no containers, volumes or networks left |
| Same stand-in as a local command | 43 passed, 2 untested because they need a container |
| Stand-in container run as root with unbounded logs | Both problems reported as failures, as intended |
| Real `collector` service | Untested |

No collector defects to report, because there was no collector to test.

## Reproduce

Run from the repository root:

```bash
python3 lab/run.py
```

This takes about 35 seconds and exits 2 until a collector Compose file exists.

```bash
python3 lab/run.py --skip-self-test --stub
```

This takes about 65 seconds and exits 0.

## Next step

Once the collector is on `main`, merge it into this branch, run `python3 lab/run.py --report lab-report.json`, and replace this report. The collector's owner should first confirm the interpretations listed in [README.md](README.md#interpretations-to-confirm).
