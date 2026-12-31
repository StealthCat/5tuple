# IPFIX pilot runbook

**Goal** — establish that a single UniFi gateway exports usable IPFIX templates and records. Measure record volume and field coverage before choosing storage or building conversation history. This pilot is passive. No database, mirror port, gateway package, DNS change, web listener or credentials for the collector.

## 1. Record the preflight privately

| Check | What to record |
| --- | --- |
| Gateway | Confirm model, UniFi Network version, OS version, installed storage and availability of NetFlow (IPFIX). |
| Current export | Save the current settings locally. If another collector is configured, keep it in place and plan a separate feed before proceeding. |
| Receiver | A Linux Docker Engine host with Compose v2, an unused UDP 2055 and a stable private IPv4 address assigned to the host. Prefer an isolated VM. Start with 1–2 vCPUs and 2 GiB RAM for the runtime and allow extra resources for the Go image build. |
| Sender | Confirm the source IPv4 the gateway uses toward that host. It may differ from its management address. Use a routed path without NAT. |
| Access | A trusted management network, accurate host clock, an approved time window and someone able to restore the previous export settings. |

Ubiquiti lists Network 9.1+, UniFi OS 4.2.8+ and internal SSD or additional console storage for Traffic Flows and Traffic Logging, including export. Confirm in the installed UI before scheduling any changes. [UniFi requirements and export instructions](https://help.ui.com/hc/en-us/articles/32201256219799-Traffic-Flows-and-Traffic-Logging-in-UniFi-Network)

The collector uses Linux host networking so it can bind the exact destination and see the original sender. Before enabling export, apply a narrow host or upstream firewall rule permitting UDP 2055 to this address only from the gateway source. Block other senders. Avoid WAN publishing, forwarding and broad subnet permissions. IPFIX over UDP here is unencrypted and source filtering is not authentication. Use only a trusted path.

## 2. Start the receiver first

Use authorized read access to this private repo. Keep credentials out of URLs. The initial collector revision is `41c4471eb25115620cfa2834d1cfd5a07dbe53db`. Use a reviewed lab-tested revision for the live run.

```sh
git clone https://github.com/StealthCat/FlowWatch.git
cd FlowWatch
git rev-parse HEAD
docker compose version
ip -brief -4 address
ss -lun 'sport = :2055'
umask 077
cp -n .env.example .env
chmod 600 .env
```

Edit `.env` on that host. **Replace both loopback examples** for the live run. Set `FLOWWATCH_BIND` to the receiver address, `FLOWWATCH_EXPORTER` to the gateway source, and `FLOWWATCH_INTERVAL=60s`. Both addresses must be RFC 1918 IPv4 or loopback literals. IPv6 flow records travel inside the IPv4 export. The collector accepts one gateway. It uses the [GoFlow2 decoder](https://github.com/netsampler/goflow2/tree/v2.2.7/decoders/netflow) directly.

```sh
docker compose config --quiet
docker compose up -d --build collector
docker compose ps -a
ss -lun 'sport = :2055'
docker compose logs -f --no-log-prefix collector
```

Check for exactly the expected local binding. Wait for the first JSON summary. An idle row is expected before export. Ctrl-C stops following logs and leaves the collector running. No automatic restart is configured. Stop if the receiver exits, the bind address is unexpected or existing monitoring would be disrupted.

## 3. Enable a short export

In UniFi Network, open **Settings → CyberSecure → Traffic Logging → NetFlow (IPFIX)**. Choose the collector's private IPv4 and **UDP 2055**, not its Docker bridge address. Record and leave sampling at its initial setting. Keep unrelated logging and firewall policies unchanged. No gateway SSH or port mirror is needed.

Allow several minutes for templates and completed sessions. Generate normal browsing traffic from an IPv4 client, then IPv6 where available. Include an approved routed inter-VLAN transfer if useful. Compare activity windows with **Insights → Flows**. Traffic switched within a VLAN can bypass the gateway. Sampling can omit individual tests.

## 4. Decide whether to continue

Review the [summary fields](summary-v1.md). Use an initial 15-minute window. If stable, extend to a representative day under the agreed change window. Watch gateway load and `docker stats --no-stream`.

| Observation | Next check |
| --- | --- |
| No JSON rows | Check interval, container state, bind address and port conflicts. |
| All datagram counts zero | Check exporter destination, route, host firewall counters and exporter status. |
| Rejected datagrams | Confirm sender using trusted local network records. Keep the allowlist narrow. |
| Missing templates | Brief warm-up is possible. Check template refresh and stable sender port if persistent. |
| Invalid messages | Verify IPFIX version 10, port and decoder compatibility. Do not publish raw captures. |
| Templates but no records | Allow sessions to finish, confirm sampling and review multiple windows. |
| Nonzero records | Compare activity timing. Record IPv4, IPv6, VLAN, interface and sampling evidence separately. |

**Pass** when templates arrive, several active windows contain decoded records, missing templates settle, and no unexplained invalid/rejected traffic or service degradation persists. Record missing fields as unknown. A zero VLAN count, for instance, means VLAN attribution needs a different source. The pilot cannot identify clients, verify NAT attribution, prove losslessness or reconstruct bandwidth. A new pilot would be required to validate those features.

Keep the revision, duration, totals, peak records per second, resource use and gaps. For a private dashboard import, save only summary rows outside the checkout. Inspect locally before sharing.

```sh
umask 077
docker compose logs --no-color --no-log-prefix collector | grep '^{' > "$HOME/flowwatch-$(date -u +%Y%m%dT%H%M%SZ).jsonl"
```

## 5. Roll back

Restore the original UniFi export configuration first. Verify datagrams fall to zero, then run `docker compose stop collector`. Save any required final summary before `docker compose down`. Confirm UDP 2055 is released with `ss`. Remove only the pilot-specific firewall exception and retire local summary files per your retention policy. Docker logs rotate at three 5 MB files. No application volume is used.

## Local verification

From the repository root with a supported Go toolchain, run `go mod verify`, `go test -count=1 ./...` and `go vet ./...`. Tests use synthetic packets and ephemeral loopback sockets. A passing unit suite does not establish Linux Compose or gateway compatibility.
