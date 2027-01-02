# Set up 5Tuple

[Quick start](quick-start.md) · [Synthetic check](#send-four-synthetic-datagrams) · [Pilot](#plan-a-gateway-pilot) · [Troubleshooting](#troubleshooting) · [Maintenance](#maintain-the-summary-service) · [Verification](#verification-record)

**Development guide.** This walkthrough uses one Linux host and only synthetic traffic on loopback. It does not authorize a gateway change, live retention or the detail stack. For an approved single-gateway trial, use the [pilot runbook](../pilot.md).

## Choose a path

| Goal | Entry point | What runs and what persists |
| --- | --- | --- |
| Explore without an account | [Offline viewer](quick-start.md) | A browser reads synthetic data or a summary file in memory. Only the theme preference can persist in the browser. |
| Check the decoder without a gateway | [Synthetic lab](../../lab/README.md) | A temporary collector receives generated IPFIX. The lab removes its own Compose resources. |
| Run a counts-only pilot | [Root compose.yaml](../../compose.yaml) | One collector emits summary v1 to stdout. Local Docker logs retain copies. No database, login or web port. |
| Try sign-in and aggregate history | [deploy/compose.yaml](../../deploy/compose.yaml) | Collector, relay, SQLite history, API and HTTPS proxy. Named volumes keep summaries and accounts. This is the path below. |
| Investigate individual endpoints | Separate detail profile, **on hold** | Adds a writer and ClickHouse. It is off by default. No detail setup or authorization is part of this guide. |

A **datagram** is one UDP message. A **template** describes how to read the fields in its data sets. One message can carry several **records**. A single connection can produce multiple records. A **window** is a timed summary of what the collector received. No usable window means a gap.

## Set up a private dashboard

### 1. Check the host

Start with a [fresh checkout](quick-start.md#open-the-demo). Run the commands below from its root in a clean shell. Use a disposable, trusted Linux host with a browser on the same machine and an accurate clock. Times in the examples are UTC. Use a reviewed revision and record its full SHA. Keep existing collectors and monitoring hosts out of this exercise.

- Use a patched **Docker Engine server 28.0.0 or later** with default bridge port publishing and Compose 2.24+. The [deployment feature minimum](../../deploy/README.md#start-the-summary-profile) is Engine 25. This walkthrough requires 28.0.0 or later because [older engines can expose loopback ports to other hosts on the same network segment](https://docs.docker.com/engine/network/port-publishing/#publishing-ports).
- You need permission to run Docker, root access for certificate setup, OpenSSL, curl, Git, `ss` (iproute2), Bash and Python 3.9+ on a little-endian host. Builds need registry access. See [deployment requirements and limits](../../deploy/README.md#limits).
- The [collector pilot](../pilot.md#1-record-the-preflight-privately) starts at 1–2 vCPUs and 2 GiB RAM plus build headroom. The private stack has no measured production minimum. Allow space for images, build cache, history and logs. The base Compose file limits each service to one CPU and 256 MiB.
- Start with no exported `FLOWWATCH_*` or `COMPOSE_*` variables. Shell values can override file settings. Keep all configuration, certificates and output outside version control.

Before running the lab or creating resources, check the [active Docker context](https://docs.docker.com/engine/manage-resources/contexts/) in a shell without `DOCKER_HOST` or `DOCKER_CONTEXT` overrides.

```sh
git rev-parse HEAD
docker context ls
```

Read the endpoint on the row marked `*`. Confirm it is the local daemon on this disposable Linux host, normally `unix:///var/run/docker.sock`. **Stop** if the daemon is remote or you cannot confirm local isolation and default bridge publishing. The loopback addresses, socket checks, secrets directory, synthetic sender and browser must all refer to this same host.

```sh
docker version
docker compose version
```

Check the **Server** version in `docker version`. Stop if the server is older than 28.0.0, its version is unavailable or Compose is older than 2.24.

Check that the Compose project `flowwatch-private`, its volumes, `deploy/.env` and `/srv/5tuple-secrets` are unused.

```sh
docker compose ls --all
docker volume ls --filter name=flowwatch-private
ss -lun 'sport = :2055'
ss -ltn 'sport = :8443'
```

Stop on any conflict. The two socket checks should show only headings.

| Path | Example | Purpose |
| --- | --- | --- |
| Synthetic exporter → collector | `127.0.0.2` → `127.0.0.1:2055` UDP | One IPv4 source. The collector uses host networking. |
| Browser → proxy | `https://127.0.0.1:8443` TCP | The only published container port. Use the exact origin. |
| Proxy → API | Internal TCP 8443 | Private TLS on a dedicated /29. No published API or database port. History has no network. |

Run the [collector lab](../../lab/README.md) **before** starting the dashboard. Both need UDP 2055. This command runs the real collector tests on Linux.

```sh
python3 lab/run.py
```

Look for `self-test: PASS` and `integration: PASS` with exit 0. Exit 1 indicates failure and exit 2 means incomplete coverage. Stop and resolve either outcome before continuing. The stub cannot prove collector behavior.

### 2. Configure only summaries

This is a complete loopback example for [deploy/.env.example](../../deploy/.env.example). It refuses to overwrite an existing file. Use the same source alias across restarts so the history remains associated with the same exporter.

```sh
(
  set -euC
  umask 077
  alias_id=$(openssl rand -hex 16)
  cat > deploy/.env <<EOF
FLOWWATCH_BIND=127.0.0.1
FLOWWATCH_EXPORTER=127.0.0.2
FLOWWATCH_INTERVAL=5s
FLOWWATCH_SOURCE=$alias_id
FLOWWATCH_SUMMARY_RETENTION=24h
FLOWWATCH_UI_BIND=127.0.0.1
FLOWWATCH_UI_PORT=8443
FLOWWATCH_ORIGIN=https://127.0.0.1:8443
FLOWWATCH_SECRETS=/srv/5tuple-secrets
EOF
)
```

| Setting | How to choose |
| --- | --- |
| `FLOWWATCH_BIND`, `FLOWWATCH_EXPORTER` | One receiver IPv4 and one expected sender IPv4. The software accepts loopback or private IPv4 literals. Keep these loopback values for this walkthrough. |
| `FLOWWATCH_INTERVAL` | 1 second to 1 hour. The example uses 5 seconds for quick feedback. The operator pilot specifies `60s`. |
| `FLOWWATCH_SOURCE` | Random 32-character lowercase hex alias. Never use a name or IP. |
| `FLOWWATCH_SUMMARY_RETENTION` | Required. Choose 1–720 whole hours. The example uses 24 hours. The history process also defaults to a 50,000-window cap per source. |
| `FLOWWATCH_UI_BIND`, `FLOWWATCH_UI_PORT`, `FLOWWATCH_ORIGIN` | Keep the proxy on loopback. Origin is HTTPS with no path. Match the published port and omit `:443` when using 443. |
| `FLOWWATCH_API_NET` | Optional first three octets for a free private /29. Check the [default](../../deploy/compose.yaml) for route conflicts. |
| `FLOWWATCH_SECRETS` | New absolute directory outside the checkout. Keep its files out of backups and logs. |

### 3. Create certificates and start

The helper creates separate UI and API certificates. The UI certificate must cover the literal host in the origin. Do not put the port in the certificate argument. Stop on the first failure in these steps.

```sh
sudo deploy/secrets.sh summary /srv/5tuple-secrets 127.0.0.1
cd deploy
docker compose -f compose.yaml config --quiet
docker compose -f compose.yaml config --services
```

Check that the service list contains exactly `preflight`, `history`, `collector`, `api` and `proxy`. Stop if it differs. Stay in `deploy/` for the next steps.

```sh
docker compose -f compose.yaml build &&
docker compose -f compose.yaml run --rm preflight &&
docker compose -f compose.yaml up -d --wait
```

Continue only if the build and startup succeeded and the configuration check printed `preflight: ok`. Verify the services and published ports before sending any requests.

```sh
docker compose -f compose.yaml ps -a
```

Expect `preflight` to have exited with code 0 and the other four services to be up. In the **PORTS** column, only `proxy` should publish a port. You may also see `8080/tcp` without an arrow. This is an internal port declaration. Only `127.0.0.1:8443->8443/tcp` should have a host mapping. The collector receives UDP 2055 directly on the host network. Internal ports such as the API’s TCP 8443 have no host mapping.

**Stop if any check fails or the mapping differs.** Correct the settings and repeat the checks before sending any traffic or creating an administrator.

Now check the signed-out status through the proxy.

```sh
sudo curl --cacert /srv/5tuple-secrets/ui_ca -sS -o /dev/null -w '%{http_code}\n' https://127.0.0.1:8443/api/v1/status
```

**Continue to step 4 only if the request succeeds and prints `401`.** This checks the proxy and API. It says nothing about incoming flows.

### 4. Create the first administrator

```sh
docker compose -f compose.yaml run --rm accounts bootstrap -file /var/lib/accounts/accounts.json -name admin
```

Enter a unique 15–128 character password at the prompt. The bootstrap command refuses an existing account store. Never put a password in a command, environment file or screenshot.

Trust only the verified public `ui_ca` from the secrets directory in the test browser. Keep private keys on the host. [Sign in](quick-start.md#sign-in-to-an-existing-service) at `https://127.0.0.1:8443` as `admin`. Expect **Overview**. A new history can be mostly uncovered even when all services are healthy.

[Local sessions](../../api/auth/README.md) expire after 30 minutes without interaction or 12 hours overall. Polling does not extend them. Use **Account** to sign out. Summary-only access cannot provide endpoint rankings, conversations or individual flows, even for an administrator.

## Send four synthetic datagrams

Use **only** the newly created loopback setup above, with no other sender or existing data. From `deploy/`, return to the repository root. The [lab fixture](../../lab/flowlab/scenarios.py) sends one template message and three data messages through a single socket. The example records contain only documentation addresses.

```sh
cd ..
python3 -B - <<'PY'
import socket
from lab.flowlab.scenarios import DECODE

case = next(c for c in DECODE if c.name == "ipv4-ipv6")
with socket.socket(socket.AF_INET, socket.SOCK_DGRAM) as sender:
    sender.bind(("127.0.0.2", 0))
    for _, message in case.sends:
        sender.sendto(message, ("127.0.0.1", 2055))
print("Sent", len(case.sends), "synthetic datagrams")
PY
```

Wait through two complete 5-second intervals. From the repository root, ask history what it stored. This command reads the generated alias from the example file without printing it.

```sh
(
  cd deploy || exit 1
  alias_id=$(sed -n 's/^FLOWWATCH_SOURCE=//p' .env)
  docker compose -f compose.yaml exec -T history /flowwatch-history report \
    -db /var/lib/flowwatch/history.db -source "$alias_id" -last 1h
)
```

The sender prints `Sent 4 synthetic datagrams` when it hands the messages to UDP. Verify **receipt and decoding** separately. The report's `totals` values are decimal strings. Compare the whole range because the messages can cross a window boundary.

| Evidence | Expected after one send |
| --- | --- |
| `datagrams`, `rejected` | 4 received, 0 from another sender |
| `templates`, `missing_template`, `invalid` | 3 template records, 0 missing-template messages, 0 invalid messages |
| `records`, `ipv4`, `ipv6`, `octets` | 6 ordinary records, 3 with IPv4, 2 with IPv6, 1,307 forward octets |

Run the report again after another window. With no more input, `windows` should increase and totals should stay the same. Check `status.last_receipt_utc` and `status.newest_window_end_utc` separately. A new empty window is evidence the collector reported, even if no exporter sent anything. A gap is time without a usable observation. Expect uncovered time before installation and possibly a pending interval at the end.

![Collector health in a separate synthetic incident. Three striped columns show messages that could not be fully decoded, alongside solid decoded columns and the incident details.](images/setup/collector-health.png)

This illustration uses a **different synthetic incident** to show how a problem appears.

1. Choose **Collector** and a range containing the event. Refresh the view or return to live time if you paused it.
2. The striped portions show messages that were not fully decoded. Here templates were missing for 15 minutes.
3. Solid blue marks decoded datagrams. A datagram can contain many records. Compare **Received and decoded** with the report.
4. Expand **Decode problem** for the interval and checks. A current recovery message can coexist with an earlier failure.

## Plan a gateway pilot

**Stop at the synthetic check unless the site owner separately approves a pilot.** Follow the [pilot runbook](../pilot.md) from its first step, including the private preflight and complete rollback. It uses the **root** `compose.yaml`, project `flowwatch-pilot` and no web service. Do not reuse this dashboard setup to collect real traffic.

This UniFi example uses reserved documentation addresses for planning. The collector will reject these addresses in its configuration. Check [gateway and storage requirements](../pilot.md#1-record-the-preflight-privately) on the installed version.

| Field | Fictional example |
| --- | --- |
| Export menu | UniFi Network → Settings → CyberSecure → Traffic Logging → NetFlow (IPFIX), if available on that model and version |
| Protocol | IPFIX version 10 over UDP with refreshed templates. Do not substitute NetFlow v5 or v9. |
| Destination | Receiver `192.0.2.20`, UDP 2055 |
| Expected source | Gateway egress `192.0.2.10`, possibly different from its management address |
| Sampling | Record the current value privately and leave it unchanged. Never infer unsampled link throughput from the counts. |

For an approved run use the actual RFC 1918 addresses privately. Preserve the sender address across a trusted route without NAT. Permit only the gateway to reach the receiver's UDP port. UDP here is unencrypted and source filtering does not authenticate the sender. Never expose it to the internet.

If a second destination would redirect or disturb existing monitoring, stop. The smoke test lasts **at most 15 minutes**, including warm-up. Follow the [stop conditions](../pilot.md#6-stop-conditions) and [roll back](../pilot.md#7-roll-back) even after success. A 24-hour baseline requires separate review and approval after rollback.

## Troubleshooting

| Symptom | Check first |
| --- | --- |
| No sign-in page | The root Compose project and offline viewer have no login. Check the project, `docker compose -f compose.yaml ps -a` in `deploy/`, and the exact HTTPS origin. Loopback is local to the browser's machine. |
| Preflight fails or a service restarts | Check the named variable and port conflicts. Inspect `docker compose -f compose.yaml logs --tail 20 collector` privately. Never stop an unrelated listener. After resolving a conflict, use the [restart sequence](../../deploy/README.md#look-after-it). |
| TLS warning, 401 or 429 | Verify hostname, clock and CA before entering credentials. A 401 before login is expected. Sign in again after expiry. Honor `Retry-After` on a 429. For a lost administrator password use the [host recovery procedure](../../api/auth/README.md#create-and-recover-admins). |
| Healthy services, no receipts | Check the selected range and most recent accepted datagram. Confirm the receiver address, source IPv4 and UDP port. Rising `rejected` means another source reached the socket. Do not widen the allowlist. |
| Receipts but no records | Inspect `invalid` and `missing_template`. Confirm IPFIX v10 and that templates and data use the same source port and observation domain. A restart clears [template state](../../collector/README.md). Follow pilot stop conditions for persistent errors. |
| Totals missing or too high | Compare the alias, retention, `gaps` and `overlap_seconds`. Check for two collectors using one alias. A relay can lose windows if history stalls. Never fill gaps with zeros. |
| Detail page unavailable | Expected in summary mode. Investigate coverage through Overview and Collector. Do not enable detail to fix a missing summary. |

## Maintain the summary service

The following operations refer to the isolated summary project in `deploy/`. Record and confirm the project, image tags and volume names before changes.

- **Privacy and retention.** Follow [privacy boundaries](../architecture/privacy.md) and the [daily log-age check](../operations/log-retention.md). Rotation at three 5 MB files per container does not enforce the seven-day log limit. Prevent forwarding and unapproved backups. The SQLite history contains aggregate counts and timing. Account data lives in its own volume. The held [detail profile](../../storage/clickhouse/README.md) has separate limits of 2–24 hours for raw records. Longer site totals require separate gateway verification. Leave both detail switches unset.
- **Backup and recovery.** With approval, stop the collector, history and API together. Use the [summary backup and isolated restore procedure](../../deploy/README.md#back-up-and-restore-summaries) with the correct project and image tag. Protect the archive with encryption and an expiry date. Never snapshot detail volumes, accounts, secrets or logs. Restore only into an empty separate project with the same source alias and fresh secrets and accounts. Verify the report and sign-in before use. Expired windows are removed when history starts. Backups do not expire by themselves.
- **Update and rollback.** Record the old commit, `FLOWWATCH_TAG` and settings. Make the allowed backup first. Build a reviewed revision under a distinct tag, run preflight **before** replacing services and repeat the startup checks. Do not send fixtures to a live receiver. Roll back to the previous revision, tag and settings only with compatible storage. Otherwise restore separately. Expect collection gaps during stops and new sign-in after API restarts. [Generated certificates](../../deploy/README.md#look-after-it) last 397 days and require manual renewal.
- **Stop or uninstall.** `docker compose -f compose.yaml down` stops this project and preserves its volumes. To erase an approved disposable installation, verify the project and backups first, then follow the [destructive removal instructions](../../deploy/README.md#look-after-it). Remove only this project's secrets and test CA trust. For a gateway pilot, the operator rollback comes first.

## Verification record

Development revision [0106caa](https://github.com/StealthCat/5tuple/commit/0106caaab6399c6a7a28dee66462bfb8b6e4be1c). All examples are synthetic.

| Check | Environment and result |
| --- | --- |
| Fresh checkout and viewer | Windows, Git 2.56.1, Chrome 159.0.8154.113 headless, Playwright 1.63.0 and Node 24.22.3. Demo, gap, peak, window table and file import checked. The sign-in and Collector illustrations use intercepted fixture responses. |
| Collector and history | Go 1.27.5 and Python 3.14.7 on Windows. Native binaries on loopback yielded the four-datagram totals above and an idle window. The history report and file viewer agreed. |
| Configuration only | Standalone Compose 5.8.0 rendered both the collector-only and summary models. Git Bash and OpenSSL 4.1.0 generated the example configuration. The preflight script accepted it and rejected invalid retention, exporter and origin values. |
| Pending | Linux Docker build and startup, full lab, TLS trust, first sign-in against a running service, upgrade, restore, teardown and final clean release-candidate rehearsal under [#47](https://github.com/StealthCat/5tuple/issues/47). No gateway or live data was used. |

This checkout does not establish production readiness or hardware compatibility. Consult the [roadmap](https://github.com/StealthCat/5tuple/issues/1) for integration status. The UniFi export example requires no controller API. Separate identity, DNS and geography examples are not services in the summary profile.
