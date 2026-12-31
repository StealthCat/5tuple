# FlowWatch lab

Black-box validation of the IPFIX collector on a disposable Linux Docker host. The lab generates its own IPFIX v10 messages, sends them over loopback, and compares the collector's stdout with [summary v1](../docs/summary-v1.md). All traffic is synthetic. Nothing here shows how a real gateway behaves.

## Run it

From the repository root:

```bash
python3 lab/run.py --report lab-report.json
```

This runs the harness self-tests, then finds the collector's Compose file (repository root, then `collector/`), builds the `collector` service and tests it. Keep the report out of Git.

| Exit code | Meaning |
| --- | --- |
| 0 | Self-tests and every integration check passed |
| 1 | At least one check failed |
| 2 | Nothing failed, but integration is untested or only partly tested; the reason is printed |

Other modes:

- `--compose-file PATH` names the Compose file explicitly.
- `--command "./collector"` tests a local binary without Docker. Non-root and log-size checks are marked `UNTESTED`, so integration is at best `PARTIAL`.
- `--stub` runs the Compose checks against the stand-in in `stub/`. This tests the lab, not FlowWatch, and integration stays `UNTESTED`.
- `--interval N` sets the window length in seconds (default 3).

## Requirements

- Linux on a little-endian CPU, Python 3.9 or later (standard library only)
- Docker Engine with Compose v2, run by a user who can reach the daemon
- UDP port 2055 free. The lab refuses to start otherwise.
- Registry access if the image has to be built

The service must use host networking, so that it can bind `127.0.0.1` and see `127.0.0.2` as the source.

## Expected output

A pass ends like this. Each check also prints its own `PASS`, `FAIL` or `UNTESTED` line, and failures show expected and actual counts.

```
self-test: PASS
integration: PASS
```

## What is checked

| Area | Checks |
| --- | --- |
| Startup | Exits nonzero with no rows when a setting is missing, empty or invalid. Tried through the Compose file, then on the image itself, because `${VAR:?}` in Compose can hide a collector that does not validate. |
| Decoding | IPv4, IPv6, VLAN, interfaces, octet deltas, sampling options, missing templates, refresh, variable-length fields, padding, malformed lengths, wrong source |
| Windows | Idle rows, exact totals over several windows, independent rows, duration, contiguous end times |
| Runtime | Binds only the configured address, no TCP listener, non-root, bounded log size, no stderr flood |
| Stop and restart | Final partial row, exit code 0, socket released, templates forgotten after restart |
| Output | Every line matches v1; no addresses or packet contents on stdout or stderr |
| Cleanup | No containers, volumes or networks left from the lab's own project |

Expected counts are hand-written in `flowlab/scenarios.py`.

## Safety

Traffic only goes between `127.0.0.x` addresses. Each run uses its own Compose project, `flowwatch-lab-<pid>`, ignores any `.env` file, and removes only that project's containers, volumes, networks and locally built images.

## Interpretations to confirm

The brief and contract leave these open. The lab takes the strict reading:

1. `FLOWWATCH_INTERVAL` is required, with no default. `compose.yaml` currently defaults it to 60s, so two checks fail; see [REPORT.md](REPORT.md).
2. `FLOWWATCH_BIND` rejects wildcard addresses.
3. A graceful stop exits 0.
4. "No addresses in normal logs" covers stderr too, including a startup line such as `listening on 127.0.0.1:2055`.
5. Rows contain no undocumented keys. Consumers must ignore them, but the producer should not add them without a contract change.
6. An empty UDP datagram is `invalid`.

Not asserted, because the contract does not say: extra bytes after a complete message, template withdrawals, reserved set IDs, sequence gaps, and whether valid sets before a malformed one count.
