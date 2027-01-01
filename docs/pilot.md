# IPFIX pilot runbook

**Goal** — establish that a single UniFi gateway exports usable IPFIX templates and records. Measure record volume and field coverage before choosing storage or building conversation history. This pilot is passive. No database, mirror port, gateway package, DNS change, web listener or credentials for the collector.

**Operator only.** This guide authorizes nothing by itself. It describes two separate runs, each with its own approval and a full rollback:

| Run | Export is on for | Starts only when |
| --- | --- | --- |
| [Smoke test](#4-smoke-test) | At most 15 minutes, warm-up included | The site owner approved the smoke test |
| [Baseline](#5-baseline) | 24 hours | The smoke test passed, was fully rolled back and reviewed, and the site owner then approved the baseline |

**Rules for both**

- Existing monitoring stays as it is. Its collector, feed and settings are never changed.
- Stop at the first failed check. Do not work around it.
- Only counts leave the collector. No packet capture, addresses, names, flow records or detail output.
- An operator is reachable throughout, and so is a named person who can restore the gateway.

## 1. Record the preflight privately

Nothing is changed in this step. Keep the answers in a private worksheet outside Git, chat and tickets.

| Check | What to record |
| --- | --- |
| Gateway | Confirm model, UniFi Network version, OS version, installed storage and availability of NetFlow (IPFIX). |
| Current export | Save the current settings locally. The person who would restore them reads them back. |
| Existing monitoring | Its owner records the normal receive rate and what counts as a disturbance. |
| Receiver | A Linux Docker Engine host with Compose v2, an unused UDP 2055 and a stable private IPv4 address assigned to the host. **Not the host of an existing collector.** Prefer an isolated VM. Start with 1–2 vCPUs and 2 GiB RAM for the runtime and allow extra resources for the Go image build. Python 3.9 or later runs the lab and the checks below. |
| Sender | Confirm the source IPv4 the gateway uses toward that host. It may differ from its management address. Use a routed path without NAT. |
| Access | A trusted management network, accurate host clock, an approved time window and someone able to restore the previous export settings. |
| Logs | Container logs on the host are not forwarded, backed up or part of a snapshot. |
| Limits | Highest acceptable gateway load and pilot traffic, agreed with the site owner. The [synthetic benchmark](../bench/collector/RESULTS.md) is background only. It does not set or approve a site limit. |

Ubiquiti lists Network 9.1+, UniFi OS 4.2.8+ and internal SSD or additional console storage for Traffic Flows and Traffic Logging, including export. Confirm in the installed UI before scheduling any changes. [UniFi requirements and export instructions](https://help.ui.com/hc/en-us/articles/32201256219799-Traffic-Flows-and-Traffic-Logging-in-UniFi-Network)

### Independent export path

Look at the export settings without saving anything.

| What you find | Decision |
| --- | --- |
| No export is configured, and nothing depends on one | Continue |
| A second destination can be added, and the existing entry and shared settings stay untouched | Continue |
| One destination only, and it is in use | **Stop.** Do not repoint it |
| A second destination changes shared sampling, timeouts or templates, or restarts the existing export | **Stop** |
| It needs a relay, mirror port or change at the existing collector | **Stop.** That is a separate change with its own approval |
| The installed version leaves it unclear | **Stop** until the vendor or a test device settles it |

### Placeholders

| Placeholder | Meaning |
| --- | --- |
| `<COMMIT>` | Full 40-character SHA, reviewed and passing CI, selected by the operator and the integration lead. **Both runs use the same one.** |
| `<RECEIVER_IP>`, `<EXPORTER_IP>` | Receiver address, and the source address of the gateway |
| `<HARD_STOP>` | Latest start of the rollback, early enough to finish inside the approved window |

## 2. Prepare the receiver

The collector uses Linux host networking so it can bind the exact destination and see the original sender. Plan a narrow host or upstream firewall rule permitting UDP 2055 to `<RECEIVER_IP>` only from `<EXPORTER_IP>`. Block other senders. Avoid WAN publishing, forwarding and broad subnet permissions. IPFIX over UDP here is unencrypted and source filtering is not authentication. Use only a trusted path.

Use authorized read access to this private repo. Keep credentials out of URLs. Use a new directory:

```sh
git clone https://github.com/StealthCat/FlowWatch.git flowwatch-pilot
```

```sh
cd flowwatch-pilot && git checkout --detach <COMMIT> && git rev-parse HEAD
```

The printed SHA must equal `<COMMIT>`. Save the [helper](#helper) as `pilot.py` in this directory. It must report that the project name is unused:

```sh
python3 -I pilot.py unused
```

The port must be free. This lists nothing below the header:

```sh
ss -lun 'sport = :2055'
```

Run the synthetic lab. It uses loopback only and must end with `integration: PASS`:

```sh
python3 lab/run.py
```

```sh
umask 077 && cp -n .env.example .env && chmod 600 .env
```

Edit `.env` with an editor, so that addresses stay out of the shell history. **Replace both loopback examples.** Set `FLOWWATCH_BIND` to the receiver address, `FLOWWATCH_EXPORTER` to the gateway source, and `FLOWWATCH_INTERVAL=60s`. Both addresses must be RFC 1918 IPv4 literals. IPv6 flow records travel inside the IPv4 export. The collector accepts one gateway. It uses the [GoFlow2 decoder](https://github.com/netsampler/goflow2/tree/v2.2.7/decoders/netflow) directly.

Check the effective configuration without printing it. This fails if Compose cannot render the file, or if there is another service or any setting beyond summaries:

```sh
python3 -I pilot.py config
```

Build ahead of the window. Both runs use this image:

```sh
docker compose -p flowwatch-pilot build collector
```

**Always pass `-p flowwatch-pilot`.** With the default name, `down` could remove another FlowWatch collector on the same host.

## 3. Start sequence

Both runs start this way.

1. Confirm the approval for **this** run, the window, `<HARD_STOP>`, and that the person who restores the gateway is reachable.
2. Take a fresh healthy reading of existing monitoring from its owner.
3. Repeat `unused`, `config` and the `ss` check. Any failure ends the attempt. Do not remove anything to make them pass.
4. Add the firewall rule.
5. Start the receiver **before** the export:

   ```sh
   docker compose -p flowwatch-pilot up -d --no-build collector
   ```

   ```sh
   python3 -I pilot.py status
   ```

   Write down the full container and image IDs. For the baseline, the image ID must equal the one from the smoke test. `ss` must show exactly `<RECEIVER_IP>:2055`.
6. Wait for one row with `"datagrams":0`. An idle row is expected before export. No automatic restart is configured.

   ```sh
   docker compose -p flowwatch-pilot logs --no-log-prefix --tail 1 collector
   ```

7. In UniFi Network, open **Settings → CyberSecure → Traffic Logging → NetFlow (IPFIX)**. Add the **separate** destination: the collector's private IPv4 and **UDP 2055**, not its Docker bridge address. Record and leave sampling at its initial setting. Keep unrelated logging and firewall policies unchanged. No gateway SSH or port mirror is needed. Write down the UTC time.
8. Within 5 minutes, take a second reading of existing monitoring. If it is disturbed, roll back.

## 4. Smoke test

The export is on for **at most 15 minutes, warm-up included**. Start the rollback at 15 minutes or `<HARD_STOP>`, whichever is first. Never extend the smoke test into the baseline.

Generate normal browsing traffic from an IPv4 client, then IPv6 where available. Include an approved routed inter-VLAN transfer if useful. Compare activity windows with **Insights → Flows**. Traffic switched within a VLAN can bypass the gateway. Sampling can omit individual tests.

Run `status` every few minutes and watch the [stop conditions](#6-stop-conditions). Then [roll back completely](#7-roll-back), also after a pass.

| Result | When |
| --- | --- |
| **Pass** | Templates arrive, several active windows contain decoded records, missing templates have settled, there is no unexplained invalid or rejected traffic, no disturbance or degradation, and the rollback is complete |
| **Incomplete** | Templates or records did not settle within the 15 minutes. Do not wait longer |
| **Fail** | Any stop condition, or a rollback step that failed |

Anything but a pass needs a new approval before another attempt.

## 5. Baseline

Start only with its own approval, after the smoke test was reviewed. Use the same `<COMMIT>` and image, a new window and the full [start sequence](#3-start-sequence).

1. The 24 hours start at the first full window with records. Write down that UTC time.
2. Check after 15 minutes, 1 hour and 4 hours, then at least every 8 hours: `status`, `figures` up to now, the gateway, and a reading from the owner of existing monitoring.
3. Do not restart the collector. A restart loses its templates and hides a fault. If it stops, roll back and report the baseline as incomplete.
4. After 24 hours or at `<HARD_STOP>`, whichever is first, write down the UTC time and roll back.

Docker logs rotate at three 5 MB files, far more than a day of 60-second rows. No application volume is used.

## 6. Stop conditions

Roll back at once. No further approval is needed.

| Sign | Limit |
| --- | --- |
| Existing monitoring | Any disturbance reported by its owner |
| Gateway or traffic | Beyond the limits agreed in the preflight |
| Collector | `status` fails, or datagrams dropped at the socket increase |
| `rejected` | Any that is unexplained. Another sender can reach the port |
| `invalid` | Still arriving after the first 5 minutes |
| `missing_template` | Smoke test: not settled at the end. Baseline: still present 30 minutes after the export started. Both: repeated spikes |
| Privacy | An address, name or packet content in any output |
| People or time | The person who restores the gateway is unreachable, or `<HARD_STOP>` is reached |

A disturbance, repeated spikes and `<HARD_STOP>` always come before the 30 minutes. `unknown` drops are not zero. Record them as unknown.

| Observation | Next check |
| --- | --- |
| No JSON rows | Check interval, container state, bind address and port conflicts. |
| All datagram counts zero | Check exporter destination, route, host firewall counters and exporter status. |
| Rejected datagrams | Confirm sender using trusted local network records. Keep the allowlist narrow. |
| Missing templates | Brief warm-up is possible. Check template refresh and stable sender port if persistent. |
| Invalid messages | Verify IPFIX version 10, port and decoder compatibility. Do not publish raw captures. |
| Templates but no records | Allow sessions to finish within the approved time, confirm sampling and review multiple windows. |
| Nonzero records | Compare activity timing. Record IPv4, IPv6, VLAN, interface and sampling evidence separately. |

## 7. Roll back

Work through every step. **If one fails, write down which, continue with the steps that are still safe, and escalate it** to the person who restores the gateway. The rollback is complete only when every step succeeded.

1. **Gateway.** Remove only the pilot destination. Compare every setting with the saved copy. Write down the UTC time.
2. **Existing monitoring.** Its owner confirms a normal reading.
3. **Quiet.** After 3 minutes, check for two full windows without datagrams since that time:

   ```sh
   python3 -I pilot.py quiet <TIME>
   ```

   This needs the last two rows to be full, consecutive and empty. Repeat if needed, but **stop trying 5 minutes after step 1**. A stopped collector cannot show silence. In both cases record "quiet not verified", check the export on the gateway again and go on.
4. **Confirm the container** before stopping it, using the full ID written down at the start:

   ```sh
   python3 -I pilot.py same <ID>
   ```

   **If it does not match, do not stop or remove anything on this host.** Skip steps 5 to 7, treat the quiet check and any figures as invalid, continue with step 9 and escalate.
5. **Stop the collector.** Do this even if the gateway cannot be reached. It sends UDP without waiting for an answer, so a missing receiver does not hold it up.

   ```sh
   docker compose -p flowwatch-pilot stop collector
   ```

6. **Keep the figures.** Run [`figures`](#8-figures) and copy the output to the private worksheet **now**. If it fails, record that the run has no valid figures. Do not repair rows by hand.
7. **Remove the container.** Repeat `same <ID>`. After a clean stop it reports exit code 0. On a mismatch, do not remove anything and escalate. Removal also deletes its logs:

   ```sh
   docker compose -p flowwatch-pilot down
   ```

8. **Port.** Confirm UDP 2055 is released with `ss`, and that `unused` passes again.
9. **Firewall.** Remove only the pilot-specific exception.
10. **Files.** After the last run, and only once nothing is left to escalate, delete `.env` and the checkout. Retire the worksheet per your retention policy.

## 8. Figures

Give the exact interval. Use the time the export was added and the time just before it was removed. For the baseline, start at the first full window with records.

```sh
python3 -I pilot.py figures <START> <END>
```

Only full 60-second windows entirely inside the interval count, so preflight, rollback and the short last window are left out. Up to a minute at each end is therefore not covered. A window is full if it lasts 60 seconds with less than one second of drift. The command prints totals and rates, nothing is saved, and it refuses empty, cut-off, malformed, repeated, overlapping or future rows instead of skipping them.

Review the [summary fields](summary-v1.md). When reading the result:

- **Rates are 60-second averages.** The highest one is not a one-second peak, and nothing here can show one.
- **`complete: no`** means time is missing, including a whole window at either end. That time is unknown, not idle.
- **Template cadence** is only as precise as the windows. If the longest interval approaches 90 minutes, templates expire in between, and the [collector limits](../collector/README.md) need review. Look for recurring missing-template spikes over several refresh periods.
- **Record missing fields as unknown.** A zero VLAN count, for instance, means VLAN attribution needs a different source.

The pilot cannot identify clients, verify NAT attribution, prove losslessness or reconstruct bandwidth. UDP loss on the way is invisible. A new pilot would be required to validate those features.

## 9. Report

Only this redacted record goes on the ticket, after a second person has checked it:

```text
Commit:
Run:                         smoke | baseline
Result:                      pass | fail | incomplete | stopped in preflight
Interval, covered, gaps:     <hours>, <seconds>, <count and seconds>
Independent export path:     yes | no
Records/s, 60 s averages:    median, highest
Windows without records:
Rejected, invalid:
Missing-template windows:    <count>, settled yes | no
Longest template interval:   <seconds> | unknown
Fields seen:                 IPv4, IPv6, VLAN, interface, sampling: yes | not observed
CPU, memory:                 highest reading
Datagrams dropped:           <count> | unknown
Existing monitoring:         undisturbed yes | no
Rollback:                    complete yes | no, steps that failed
Detailed collection:         recommend go | no-go, and why
```

Leave out addresses, host and site names, gateway model and versions, exact times, screenshots, settings, raw rows and logs. Timing can reveal when people are home or at work. A recommendation to go does not approve detailed collection. That needs its own approval and privacy review.

No summary file is needed. If the site owner allows one anyway, the [privacy policy](architecture/privacy.md) requires owner-only encrypted storage outside synced folders and Git, and deletion within 24 hours.

## Helper

Only the Python standard library is used. It reads Docker and `/proc/net/udp`, changes nothing and writes no file.

<details>
<summary>pilot.py</summary>

```python
#!/usr/bin/env python3
"""Checks for the pilot. Prints counts and fixed messages, never an address, name or raw row."""
import datetime, ipaddress, json, math, re, socket, statistics, struct, subprocess, sys

PROJECT = "flowwatch-pilot"
LABEL = "label=com.docker.compose.project=" + PROJECT
SETTINGS = {"FLOWWATCH_BIND", "FLOWWATCH_EXPORTER", "FLOWWATCH_INTERVAL"}
COUNTS = ["datagrams", "rejected", "invalid", "missing_template", "templates", "options",
          "records", "ipv4", "ipv6", "vlan", "interfaces", "sampling", "octets"]


def docker(*args):
    try:
        r = subprocess.run(["docker", *args], capture_output=True, text=True, timeout=60)
    except (OSError, subprocess.TimeoutExpired, UnicodeError):
        sys.exit("FAIL: docker did not answer")
    if r.returncode:
        sys.exit("FAIL: docker " + args[0] + " failed")  # its message can hold settings
    return r.stdout


def settings_ok(env):
    if {k for k in env if k.startswith("FLOWWATCH_")} != SETTINGS:
        sys.exit("FAIL: settings are missing, or something besides summaries is configured")
    if env["FLOWWATCH_INTERVAL"] != "60s":
        sys.exit("FAIL: the interval is not 60s")
    try:
        ips = [ipaddress.IPv4Address(env[k]) for k in ("FLOWWATCH_BIND", "FLOWWATCH_EXPORTER")]
    except ValueError:
        sys.exit("FAIL: an address is not an IPv4 literal")
    nets = [ipaddress.ip_network(n) for n in ("10.0.0.0/8", "172.16.0.0/12", "192.168.0.0/16")]
    if ips[0] == ips[1] or not all(any(i in n for n in nets) for i in ips):
        sys.exit("FAIL: addresses must be different RFC 1918 literals, not the loopback examples")


def container():
    ids = docker("ps", "-aq", "--no-trunc", "--filter", LABEL).split()
    if len(ids) != 1:
        sys.exit("FAIL: expected exactly one pilot container, found %d" % len(ids))
    return ids[0], json.loads(docker("inspect", ids[0]))[0]


def now():
    return datetime.datetime.now(datetime.timezone.utc).timestamp()


def full(r):
    return abs(r["seconds"] - 60) < 1


def moment(text):
    m = re.fullmatch(r"(\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d)(\.\d+)?Z", text)
    if not m:
        raise ValueError
    return datetime.datetime.fromisoformat(m[1] + "+00:00").timestamp() + float(m[2] or 0)


def rows(cid):
    """Every row since the container started, or an exit. Rows are never repaired or skipped."""
    text = docker("logs", cid)
    if not text or not text.endswith("\n"):
        sys.exit("FAIL: the output is empty or cut off")
    out = []
    for n, line in enumerate(text.splitlines(), 1):
        try:
            r = json.loads(line)
            end, secs = moment(r["end_utc"]), r["seconds"]
            good = (type(r["schema"]) is int and r["schema"] == 1
                    and type(secs) in (int, float) and math.isfinite(secs) and secs > 0
                    and all(type(r[k]) is int and r[k] >= 0 for k in COUNTS))
        except (ValueError, KeyError, TypeError, AttributeError):
            good = False
        if not good:
            sys.exit("FAIL: line %d is not a valid summary row" % n)
        if out and (end <= out[-1]["end"] or end - secs <= out[-1]["end"] - 1):
            sys.exit("FAIL: line %d repeats or overlaps an earlier window" % n)
        if end > now():
            sys.exit("FAIL: line %d ends in the future. Check the clock" % n)
        out.append(dict(r, end=end, start=end - secs))
    return out


def unused():
    if any(docker(*c, "--filter", LABEL).strip() for c in (("ps", "-aq"), ("volume", "ls", "-q"), ("network", "ls", "-q"))):
        sys.exit("FAIL: the project name is already in use. Do not start or remove anything")
    print("OK: the project name is unused")


def config():
    c = json.loads(docker("compose", "-p", PROJECT, "config", "--format", "json"))
    if set(c.get("services", {})) != {"collector"}:
        sys.exit("FAIL: unexpected services")
    s = c["services"]["collector"]
    if s.get("volumes") or s.get("ports") or s.get("network_mode") != "host" or s.get("restart", "no") != "no":
        sys.exit("FAIL: the service differs from the reviewed pilot")
    settings_ok(s.get("environment") or {})
    print("OK: summary-only, one service")


def drops(env):
    want = "%08X:0807" % struct.unpack("=I", socket.inet_aton(env["FLOWWATCH_BIND"]))
    try:
        with open("/proc/net/udp") as f:
            found = [l.split() for l in f if l.split()[1] == want]
    except (OSError, IndexError):
        found = []
    return found[0][-1] if len(found) == 1 else "unknown"


def status():
    cid, c = container()
    env = dict(e.split("=", 1) for e in c["Config"]["Env"] or [])
    settings_ok(env)
    if not c["State"]["Running"] or c["State"]["OOMKilled"] or c["RestartCount"]:
        sys.exit("FAIL: the collector stopped, restarted or ran out of memory")
    print("OK: running")
    print("container:", cid)
    print("image:", c["Image"])
    print("cpu and memory now:", docker("stats", "--no-stream", "--format", "{{.CPUPerc}} {{.MemUsage}}", cid).strip())
    print("datagrams dropped at the socket:", drops(env))


def same(recorded):
    cid, c = container()
    if cid != recorded:
        sys.exit("FAIL: this is not the recorded container. Do not stop or remove it")
    print("OK: the recorded container,", "running" if c["State"]["Running"] else "stopped with exit code %d" % c["State"]["ExitCode"])


def figures(start, stop):
    a, b = moment(start), moment(stop)
    if b <= a or b > now():
        sys.exit("FAIL: the end is not after the start, or lies in the future")
    inside = [r for r in rows(container()[0]) if r["start"] >= a and r["end"] <= b]
    w = [r for r in inside if full(r)]
    if not w:
        sys.exit("FAIL: no full window in that interval")
    holes = [y["start"] - x["end"] for x, y in zip(w, w[1:])]
    holes = [h for h in holes if h >= 1]
    edges = [w[0]["start"] - a, b - w[-1]["end"]]
    rate = lambda k: [r[k] / r["seconds"] for r in w]
    seen = [r["end"] for r in w if r["templates"]]
    show = lambda k, v: print("%-42s %s" % (k, v))
    show("complete", "no" if holes or max(edges) >= 60 or len(w) != len(inside) else "yes")
    show("interval, seconds", round(b - a))
    show("covered by full windows, seconds", round(sum(r["seconds"] for r in w)))
    show("gaps, count and seconds", "%d, %d" % (len(holes), sum(holes)))
    show("not covered at start and end, seconds", "%d, %d" % tuple(edges))
    show("windows used, partial windows excluded", "%d, %d" % (len(w), len(inside) - len(w)))
    show("records/s, median of 60 s averages", "%.2f" % statistics.median(rate("records")))
    show("records/s, highest 60 s average", "%.2f" % max(rate("records")))
    show("datagrams/s, highest 60 s average", "%.2f" % max(rate("datagrams")))
    show("windows without records", sum(not r["records"] for r in w))
    show("windows with missing templates", sum(r["missing_template"] > 0 for r in w))
    show("  of these in the last 5 windows", sum(r["missing_template"] > 0 for r in w[-5:]))
    show("windows with templates", len(seen))
    show("longest time between them, seconds", round(max(y - x for x, y in zip(seen, seen[1:]))) if len(seen) > 1 else "unknown")
    for k in COUNTS[:-1]:
        show("total " + k, sum(r[k] for r in w))


def quiet(since):
    cid, c = container()
    if not c["State"]["Running"]:
        sys.exit("NOT VERIFIED: the collector is not running, so it cannot show silence")
    a, w = moment(since), rows(cid)[-2:]  # the last two as they are, nothing filtered out
    if any(r["datagrams"] for r in w if r["start"] >= a):
        sys.exit("NOT QUIET: datagrams still arrive")
    if (len(w) < 2 or not all(full(r) and r["start"] >= a for r in w)
            or w[1]["start"] - w[0]["end"] >= 1 or now() - w[1]["end"] > 90):
        sys.exit("NOT VERIFIED: the last two rows are not recent, full and consecutive since then")
    print("OK: two full windows without datagrams")


commands = {"unused": (unused, 0), "config": (config, 0), "status": (status, 0), "same": (same, 1), "figures": (figures, 2), "quiet": (quiet, 1)}
if len(sys.argv) < 2 or sys.argv[1] not in commands or len(sys.argv) - 2 != commands[sys.argv[1]][1]:
    sys.exit("usage: pilot.py unused | config | status | same ID | figures START END | quiet SINCE   (times as 2026-01-01T00:00:00Z)")
try:
    commands[sys.argv[1]][0](*sys.argv[2:])
except (ValueError, KeyError, TypeError, IndexError):
    sys.exit("FAIL: unexpected input, or a time not written as 2026-01-01T00:00:00Z")
```

</details>

## Local verification

From the repository root with a supported Go toolchain, run `go mod verify`, `go test -count=1 ./...` and `go vet ./...`. Tests use synthetic packets and ephemeral loopback sockets. A passing unit suite does not establish Linux Compose or gateway compatibility.
