# Collector benchmark

Loads a real collector with synthetic IPFIX over loopback and accounts for every datagram. See [results](RESULTS.md) for measured capacity and advice on when to scale up.

## Run it

Use a disposable Linux host with nothing else running and UDP 2055 free on 127.0.0.1. From the repository root:

```sh
go run ./bench/collector -compose
```

This builds and runs the service from `compose.yaml`, with its memory limit, then removes it. It takes about 90 seconds and prints Markdown. Without `-compose` it builds and runs the collector directly, which needs only Go. If a run is killed, `docker compose -p flowwatch-bench down` cleans up.

| Flag | Default | Meaning |
|---|---|---|
| `-seconds` | 2 | length of each steady step; use 5 or more for figures you want to rely on |
| `-rates` | 5000,20000,40000,80000 | datagrams per second |
| `-bursts` | 50,100,500,5000 | datagrams sent as fast as possible |
| `-mixes` | full,single,templates | traffic to send, listed in `traffic.go` |

The traffic is the same on every run, except for timestamps. Addresses come from documentation ranges.

## How to read it

- **Sent** counts datagrams the kernel accepted. **Offered** is the rate asked for. If the generator cannot keep up, the row says `generator limit` and faster steps are skipped.
- **Kernel drops** come from the collector socket's own counter in `/proc/net/udp`. These datagrams arrived while its receive buffer was full.
- **Decoded** comes from summary v1 rows. The run fails if decoded plus dropped differs from sent, if anything is reported invalid, rejected or missing a template, or if any count is wrong when nothing was dropped. High loss alone is not a failure.
- **CPU** covers the collector process only, in steps of 10 ms. 100% is one core.
- **Mean queue wait** is an estimate: the average number of datagrams waiting, divided by the rate they were decoded. **Peak queue** is the most seen waiting. The queue is sampled about once a millisecond, so short peaks can be missed.
- **Drained after** is the time from the last send until the queue was empty.

The generator shares the host's CPUs with the collector. A separate sender would leave the collector slightly more room.
