# FlowWatch privacy boundaries

**Proposed for review in #16. Live detail stays off.** The [pilot](../pilot.md) answers whether a gateway is exporting usable records. It needs counts and timing. Identifying a device or looking up a name requires a separate decision. This document grants no site access and changes no collector settings.

## What crosses each boundary

1. **Gateway → collector.** The pilot accepts IPFIX on a specific private or loopback IPv4 address over UDP 2055. Restrict the path to the approved sender and receiver by firewall. UDP here is unencrypted and the source check cannot authenticate a gateway. Use an isolated trusted path or a protected tunnel. Stop if that boundary cannot be maintained.
2. **Collector → operator.** The [decoder](../../collector/summary.go) sees individual addresses in memory. Only [summary v1](../summary-v1.md) windows go to stdout, including idle windows. Keep stderr free of packet contents. No packet capture, payload fields, raw datagram archive or diagnostic dumps in any mode. Ignore unknown fields when projecting data for storage or display.
3. **Operator → offline viewer.** File access is the trust boundary. Import only locally selected summaries. Process them in memory with no upload, remote assets, telemetry or persistent browser copy. Closing the viewer leaves the source file under the operator's control.
4. **Optional private services.** A local adapter can persist summaries independently. A separate, gated path can send allowlisted flow fields through a bounded memory queue to a writer. The UI reads through the API only. Keep storage on a private service network without published database ports. Use restricted local sockets or authenticated, verified TLS between services. Encrypt persistent volumes and restrict filesystem access to the service account.
5. **API → browser and integrations.** Bind the UI privately, use HTTPS throughout, and trust forwarding headers only from the configured proxy. Allow outbound calls only from an enabled adapter to its approved destination. No public resolver fallback, browser lookups or third-party analytics.

The [pilot Compose file](../../compose.yaml) already retains stdout and stderr in Docker's local JSON logs, rotated at three 5 MB files. It has no application volume, browser service or time-based purge. An operator can also save JSON Lines. **Aggregate-only still leaves local copies.** Review log forwarding, host snapshots and file cleanup before a pilot.

## Proposed controls

These are logical policy names for future implementations. They are **not** environment variables supported by the pilot. Every switch defaults to off. A profile, reachable sink, existing volume or installed credential never enables a switch.

| Switch | Required conditions and effect |
| --- | --- |
| `summary_history` | Explicit local adapter, bounded storage and expiry. Accept only validated v1 fields. Keep stdout available with this switch off. |
| `flow_output` + `detail_storage` | Require both switches, owner approval, privacy review of the field list, successful lab checks, an authenticated sink and enforced expiry. Only then start the detail queue and writer. No standalone detail stream. |
| `identity`, `inventory`, `dns_events` | Require the detail gates. Approve each source separately with a read-only credential where needed. Inventory and DNS correlation also require identity. PTR and lease access do not grant query history access. |
| `exports` | Permit bounded, redacted aggregate reports only after an admin requests one. No detailed downloads or external delivery. Manual pilot files remain subject to the same handling rules. |
| `notifications` | Permit only approved alert types to an allowlisted HTTPS target. Send an opaque event ID, time, severity and category. Reject redirects. Never forward query text, device labels or flow fields. |
| `backups` | Permit encrypted, expiring copies of allowlisted aggregates and non-secret settings only. Keep keys separate. No detailed data, sessions, credentials, filters, logs or caches. |

Missing or invalid policy, failed authorization or unknown retention must block the affected feature. Keep the independent summary path running. On sink failure, drop expired or excess queue entries, count losses and never spool to disk or stdout. On disable, stop new work, cancel retries and reads, discard queued data, revoke access and begin deletion. Re-enabling must not replay old data.

## Access decisions

Check the session, capability, role and object scope on the server **before** reading data, including counts, autocomplete, pagination, saved links and report retrieval. Repeat before delivering queued work. Deny by default. Use generic denials without disclosing object existence. The offline viewer has no access to live APIs.

| Principal | Allowed operations |
| --- | --- |
| Anonymous, expired, revoked or unconfigured | No private data, capabilities or actions. Permit only sign-in and a minimal liveness response. |
| Viewer | Read approved aggregate windows, coverage and collection health. No device rankings, private filters, detail, export, source configuration or administration. |
| Admin | Viewer access plus account and policy administration. Detail, source reads, exports and notifications each require their own active gates. No service credential readback or bypass of owner approval. |
| Service identities | Collector sends only to its sink. Writer inserts only. API reads only scoped views. Separate restricted jobs expire data and create approved backups. Adapters cannot modify upstream systems. |

Use individual accounts, explicit first-admin setup, protected password verifiers, expiring server sessions, Secure/HttpOnly/SameSite cookies and CSRF checks for changes. Revoke sessions on logout, account disable or role change. Treat host, database and backup operators as privileged custodians outside UI controls. Limit and audit their access.

## Data handling matrix

These are proposed **maximums**, pending owner approval. A copy or derived record inherits the earliest applicable expiry. Use shorter site limits where required. Zero persistence means no durable copy, including debug logs, crash reports, temporary files and disk-backed queues. Treat anything linkable to a device, including a stable hash or a per-device rollup, as restricted detail.

| Data and classification | Minimum use and visibility | Redaction and deletion ceiling |
| --- | --- | --- |
| Summary v1, source alias, health and site-wide rollups · private | Operator or authenticated viewer. Use an opaque source alias and only site-wide totals in reports. Timing can reveal activity. | Exclude sender addresses, names and unknown keys. At most 30 days from window end for opted-in history and rollups. |
| Sender/bind addresses, ports, observation domains and templates · restricted infrastructure | Collector and host operator for binding, sender checks and decoding. Keep configured addresses in a protected local file outside version control. | Never expose in health or logs. Never copy packet buffers to durable storage. Bound and expire session state in memory. Clear it on stop. Remove config at decommission. |
| IPv4/IPv6 endpoints, ports, VLANs, interfaces, session IDs, times, counters and sampling · restricted activity | Decode transiently for counts. With detail enabled, the writer stores approved fields. Admins investigate through the API. | Omit from viewer responses and reports. No detail persistence by default. Queue at most 60 seconds in memory. Raw events and keyed rollups expire within 24 hours of observation. |
| PTR, DHCP leases, MACs, device names and network labels · restricted identity | Approved private adapters and admin only. Keep source, validity and confidence separate from observations. | No public lookup or permanent directory. Cache hits and misses in memory for at most 15 minutes or remaining source validity, whichever is shorter. Purge on reassignment or disconnect. |
| DNS queries, answers, client and decision · highly restricted activity | Approved read-only source and admin for a bounded, on-demand timeline. Leave history at the source. | No persistent copy, shared cache or domain in a report. Discard server results at request completion and clear the view on navigation or session end. Never infer a connection from a lookup. |
| Passwords, verifiers, cookies, tokens, keys and webhook URLs · secret | Only the consuming auth service, proxy or adapter. Provision via protected secret files or a secret store. Return configured status only. | Never persist plaintext passwords. Never log or export secrets. Keep credentials out of browser URLs. Expire sessions after 30 minutes idle or 12 hours total, whichever comes first. Rotate and remove old credentials on replacement, compromise or disconnect. Delete verifiers on account removal. |
| Account IDs, audit events and operational logs · private operations | Admin or host operator. Record time, opaque actor, action, result and reason code. Use fixed metric labels. | Exclude request bodies, parameters, client addresses, headers and stack data containing inputs. Rotate logs by size and delete logs and audit events within 7 days. Remove account mappings on account deletion. |
| Saved filters, alert evidence and pending deliveries · restricted if linkable | Owner within current permissions. Permit only approved redacted notification fields in a delivery queue. | Inherit the shortest source lifetime. Cancel on revocation. Discard undelivered notices within 1 hour. No persistent DNS text or names. |

### Copies and erasure

- **Browser and proxy.** Send `Cache-Control: no-store` on authenticated responses and bypass shared caches. Keep identifiers and searches out of URLs, referrers, titles, browser storage and service workers. Use opaque scoped handles for links. Clear views and pending responses on logout or loss of access. Recheck access on history navigation.
- **Files and downloads.** Default to no generated files. Authorize both creation and retrieval, escape spreadsheet formulas, use generic filenames and delete server artifacts on first retrieval or after 15 minutes, whichever comes first. Keep manual summaries and downloaded reports owner-only on encrypted local storage outside synced folders and Git. The custodian must delete them, including print and trash copies, within 24 hours or earlier source expiry. FlowWatch cannot recall a download.
- **Logs and backups.** Apply the log policy to proxy, database query logs, container output and rotated copies. Size rotation alone gives no age guarantee. The pilot operator must arrange time-based cleanup or remove pilot logs at teardown within the limit. Exclude these paths from unmanaged backups. Retain permitted encrypted backups at most 7 days and never past the earliest included data expiry. Restore offline, apply current permissions and deletions, verify expiry and only then allow reads.
- **Expiry and withdrawal.** Use UTC observation time, never ingestion or replay time. Reject expired or implausibly future records. Block reads at expiry or withdrawal immediately. Purge rows, indexes, replicas, cached results, dependent rollups and artifacts by their deadline. Start physical cleanup early enough to meet the limit. For early withdrawal, finish deletion within 24 hours or the original deadline, whichever comes first. Destroy affected backups if selective removal is unavailable. Record only counts, time and outcome. On a missed deadline, disable the affected path, alert the operator and verify cleanup before resuming.

## Synthetic negative tests

Use a disposable, loopback-only lab with a controllable UTC clock, empty volumes, local mock adapters and a fresh browser profile. Block external delivery. Use documentation addresses `192.0.2.1` and `2001:db8::1`, label `device-16.invalid`, query `lookup-16.invalid` and dummy token `TEST-ONLY-16`. Confirm each marker reaches its intended test input before checking forbidden destinations. Never upload raw test output from a site.

**Pilot smoke check.** From the repository root with Go installed, run the existing [loopback test](../../collector/main_test.go).

```sh
go test -mod=readonly -count=1 -run '^TestLoopback$' -v ./collector
```

Expect decoded IPv4 and IPv6 records, idle output and no source address markers in the captured summaries. This covers only the pilot's summary stream. The following are acceptance tests for the future stack in #44. Mark absent components untested.

| ID | Exercise | Required evidence |
| --- | --- | --- |
| P1 | Start aggregate-only with a reachable mock sink and synthetic traffic. Repeat after restart, with only one detail switch, then with missing retention. | Summary counts advance. Zero detail sink calls, queued events, detail files, detail rows or enrichment calls. An inconsistent configuration reports the affected path disabled. |
| P2 | Enable detail in the lab and confirm an admin can retrieve a seeded event. Repeat detail reads, rankings, pagination, export and admin actions anonymously, as viewer and after revocation. Retry a previously issued link. | Anonymous, expired and revoked sessions receive 401. Insufficient privileges receive 403. No restricted result, existence hint, data query or job creation. Viewer summary still works. |
| P3 | Include markers in unknown summary fields, malformed input, a filter, adapter error and mock secret. Trigger a failed request and a retry. Inspect decoded responses, URLs, headers, logs, traces, metrics, browser stores, reports and restored backups. | No marker or encoded variant in a destination forbidden by the matrix. No raw input echoed in errors. After logout, Back and pending requests reveal no previous detail. |
| P4 | Leave all integrations off, then enable each local mock with only its required dependencies. Simulate unavailable sources and a redirect. Request a report with exports off, then revoke export access between generation and retrieval. | Expect zero calls while disabled. For enabled sources, verify no upstream writes, public fallback or redirected delivery. Only allowlisted alert fields reach the mock. No file on denial. Revoked downloads fail and artifacts are purged. |
| P5 | Stall the sink, fill the queue, then disable detail with reads and retries pending. Restart and re-enable against an empty sink. | Summary continues. Loss counters advance without event text. No disk spill, stale reads, queued replay or old events delivered after restart. |
| P6 | Set short test lifetimes. Check just before and at expiry, replay an old event, restart, then restore a pre-deletion backup in isolation. Repeat with early withdrawal. | Authorized data exists before expiry. No expired or withdrawn data returns. Verify removal across storage, caches, rollups, artifacts and backups by deadline, including operator confirmation for local copies. |

Record revision, profile, simulated time, test ID, expected and observed counts, pass/fail or untested status and any corrective issue. Remove disposable files, volumes, browser profiles and mock credentials after verification.

## Review and owner decisions

- [ ] **Site owner** records purpose, permitted networks, fields, named custodians, roles, review date and withdrawal procedure privately. Approve the trusted transport path, detail switches and each optional source, recipient and export separately.
- [ ] **Site owner** approves or shortens each proposed ceiling, verifies deletion capacity and names the person responsible for logs, downloads and backup recovery. Longer retention, new data classes or broader access require a new review.
- [ ] **Privacy reviewer** checks field projections, access denials, log and cache inspection, deletion evidence and unresolved gaps against P1–P6. Verify clean aggregate-only startup and rollback independently of detail.
- [ ] **Operator** records the tested lab revision, isolation, recovery results and any limitations. Obtain explicit owner authorization before retaining any identifiable live data. Until privacy review, lab validation and approval are complete, use synthetic fixtures only for detailed work.

Implementation references include OWASP guidance on [authorization](https://cheatsheetseries.owasp.org/cheatsheets/Authorization_Cheat_Sheet.html), [logging](https://cheatsheetseries.owasp.org/cheatsheets/Logging_Cheat_Sheet.html), [session handling](https://cheatsheetseries.owasp.org/cheatsheets/Session_Management_Cheat_Sheet.html) and [TLS](https://cheatsheetseries.owasp.org/cheatsheets/Transport_Layer_Security_Cheat_Sheet.html). The retention proposals above are FlowWatch design decisions.
