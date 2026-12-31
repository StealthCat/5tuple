# Agent B — independent Linux lab validation

Work in the private StealthCat/FlowWatch repository. Branch from main as `pilot/lab-validation`. Own only `lab/**`. Read docs/summary-v1.md. Build a black-box test harness and brief run report. Start with a synthetic IPFIX v10 generator while the collector lands, then sync main before integrating.

The Linux Compose service will be `collector`. It takes `FLOWWATCH_BIND` (a single local IPv4 address), `FLOWWATCH_EXPORTER` (one allowed source IPv4 address), and `FLOWWATCH_INTERVAL` (Go duration, e.g. 5s). UDP port 2055. The collector writes summary v1 JSON Lines to stdout. Use a disposable Linux Docker host and loopback only, e.g. 127.0.0.1 as listener and 127.0.0.2 as sender. No production hosts, credentials, gateway, live packets or firewall changes.

1. Independently generate binary template and data messages, including IPv4, IPv6, VLAN, interfaces, byte deltas and sampling options. Exercise missing templates, refresh, wrong source IP, malformed length, idle windows, restart and clean stop. Check expected counts over multiple windows and match output to the contract.
2. Verify fail-closed startup for missing settings, correct UDP binding, no web listener, bounded logs, non-root runtime and no addresses or packet contents in normal logs. Confirm shutdown releases the socket and leaves no containers or volumes from your test. Use an isolated Compose project name.
3. Give a single repeatable test command, dependency list and expected outputs. Report actual environment, commit, checks run, failures and precise reproduction steps. If Docker is unavailable mark integration untested. Never claim a simulated run passed on hardware.

Return a reviewable branch or draft PR targeting main and its SHA. Do not merge, deploy or patch other directories. Flag collector defects to the owner with minimal synthetic test cases.
