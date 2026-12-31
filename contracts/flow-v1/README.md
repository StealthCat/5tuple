# Optional flow v1 contract

One `flow` describes one decoded ordinary IPFIX Data Record. One `capabilities` row describes the fields a template can provide. Neither is a connection count or a bandwidth measurement. [Summary v1](../../docs/summary-v1.md) remains the only default collector output. Never mix the streams or try to reconstruct flows from summaries.

This directory is a specification and offline checker for **synthetic data**. It starts no collector, listener or storage. Under the [privacy policy](../../docs/architecture/privacy.md), both detail switches default off. A future internal sink requires both switches, lab validation, privacy review and explicit owner approval. Treat both row types as restricted. Keep payloads, names, credentials, raw messages, actual exporter addresses and enterprise blobs out of this contract.

## Validate

From this directory with Go 1.23 or later, run the separate module explicitly. Root tests skip nested modules.

```sh
go test -count=1 ./...
go run . valid.jsonl
```

`go run . FILE` checks a file and `go run . -` reads stdin. Success is silent. Failure exits nonzero at the first bad line with a line number and fixed reason. The command embeds [schema.json](schema.json) and never echoes input.

Use UTF-8 JSON Lines, one object per line, LF or CRLF, under 64 KiB per line including its terminator. The final newline is optional. Reject blank lines, duplicate keys, nulls, extra fields and unrecognized versions. Use plain unsigned decimal integer tokens without exponents for numeric fields. **All four byte and packet counters are decimal strings** from `"0"` to `"18446744073709551615"`, with no leading zeros. Parse them as exact unsigned integers or BigInt. Keep missing or unavailable values out of sums and report their coverage separately.

Use JSON Schema 2020-12 with format assertions on. The checker additionally enforces wire framing and numeric syntax, address/family consistency, uint64 bounds and time ordering. It checks each line independently. It cannot verify the original packet, template cache, clock skew, replay history or deployment permissions.

## Envelope and identity

The wire version is `schema: "flow-v1"`. Set `kind` to `flow` or `capabilities` and include exactly the matching object. All rows carry the following envelope. Header, Set and record semantics follow [RFC 7011 sections 3 and 8](https://www.rfc-editor.org/rfc/rfc7011.html#section-3).

| Field | Evidence and scope |
| --- | --- |
| `exporter_id` | Configured opaque source alias, 32 lowercase hex digits. Keep its mapping private. Never derive it from a site address or name. |
| `session_id` | Collector-generated opaque 32-hex token per transport session epoch. Separate sender/listener tuples. Issue a fresh token after collector restart, session expiry or confirmed exporter restart. Reordering alone is insufficient evidence of restart. |
| `observation_domain` | Header Observation Domain ID, uint32. Preserve zero. Scope template state by exporter, session and domain. |
| `template_id`, `template_revision` | Data Set ID or advertised Template ID, 256–65535. Collector revision starts at 1 per scoped ID. Preserve on identical refresh, increment on replacement or reuse after withdrawal/expiry. Rotate epoch before revision overflow. |
| `sequence` | Header Sequence Number, uint32. Counts prior Data Records including Options Data Records, modulo 2^32. Template Records do not advance it. Never use alone as a unique ID. |
| `export_utc`, `received_utc` | Header Export Time in whole UTC seconds and local collector receipt time with up to nine fractional digits. Render every timestamp as RFC 3339 with uppercase T and Z. Keep the clocks distinct even when skewed. |
| `set_index`, `record_index` | Flow only. Zero-based position of the Set in this message, including template and skipped Sets, and position of the record within that Set. Do not renumber after filtering. |

## Field evidence

In `flow`, an omitted key means **absent** from the applicable evidence. A typed value including zero means **observed**. Use `"unsupported"` when the producer recognizes a representation it cannot normalize, and `"unknown"` for ambiguous or conflicting evidence. A consumer missing a capability snapshot has unknown coverage. Never default an omitted field to zero. Emit at least one mapped field, otherwise skip the record and count the omission without logging its contents.

The numbers below are standard [IANA IPFIX Information Elements](https://www.iana.org/assignments/ipfix/ipfix.xhtml). Decode valid reduced-size unsigned integers in network order. Ignore enterprise-specific fields, even when their numeric IDs match standard fields. Never pass through unmapped values. Reject malformed encodings and withhold undecodable sets until a valid scoped template exists.

| Flow field | Source and interpretation |
| --- | --- |
| `start_utc`, `end_utc` | First and last packet timestamps. Use 152/153 (milliseconds) or 150/151 (seconds) independently. Prefer milliseconds if consistent at second precision. Conflicts are unknown. End must be at or after start when both are known. No substitution from arrival time. |
| `family`, `src_addr`, `dst_addr` | IP version 60 or unambiguous address fields. Use 4 with 8/12 or 6 with 27/28. Require matching family for every literal, without zone or prefix. For conflicting families mark family and ambiguous addresses unknown. Never manufacture a pair from different layers. |
| `src_port`, `dst_port`, `protocol` | Transport ports 7/11 (uint16) and IP protocol number 4 (uint8). Preserve port 0. Omit missing ports, including for ICMP. No application, country, host identity or service inference. |
| `ingress_interface`, `egress_interface` | 10/14, uint32 interface indexes local to the exporter. Never substitute an interface name or map to a device at ingestion. |
| `ingress_vlan`, `egress_vlan` | 58/59 only. Use IDs 0–4094, preserving zero without asserting membership. Treat reserved or out-of-profile values as unknown. Do not collapse stacked tags or infer subnets. |
| `bytes_delta`, `packets_delta` | 1/2, observed forward changes since the previous report for the flow. Sum each available delta once after deduplication. |
| `bytes_total`, `packets_total` | 85/86, cumulative snapshots since metering initialization. Preserve alongside deltas. Never sum snapshots, substitute them for deltas or difference across ambiguous identity, resets or wrap. |
| `direction` | 61 only. Map 0 to `ingress` and 1 to `egress` at the observation point. Other values are unknown. This gives no WAN, client/server or upload/download attribution. |
| `nat_evidence` | `"post_translation_fields"` marks presence of 225/226, 227/228 or 281/282. Keep the observed tuple separate and omit translated values. Field presence alone cannot establish a translation, ownership or which side is internal. Absence cannot exclude NAT. |
| `sampling` | Evidence object below, or an unavailable state. Never multiply observed counters by a guessed or advertised sampling factor. |

### Sampling and capabilities

For a sampling object require `source` and at least one mapped value. `source: "record"` means direct evidence from this record. Use `"options"` only for an unambiguous Options Data Record valid at observation time in the same exporter, session and domain with matching scope. Match every applicable scope field, including selector ID 302 when present. A domain-wide scope must explicitly match the domain. Never copy the last sample setting across scopes. Prefer direct evidence, never combine different sources into one object, and return unknown on conflict, stale scope or uncertain ordering.

| Sampling key | Evidence |
| --- | --- |
| `legacy_interval`, `legacy_algorithm` | Deprecated 34/35 as exported. Preserve separately from modern selectors. |
| `selector_algorithm` | 304, packet selection method ID. |
| `packet_interval`, `packet_space` | 305/306, counts of consecutive selected and skipped packets respectively. Neither alone is a sampling rate. |

Missing sampling evidence leaves sampling status unresolved. Represent recognized but unmapped methods as unsupported. Options Data Records can update scoped metadata but never count as ordinary flows.

Send a `capabilities` snapshot on template installation or replacement. Set `template_kind` to `data` or `options` from Template Set 2 or Options Template Set 3. The `fields` object maps the flow names above to `supported` (mapped evidence is available), `unsupported` (recognized but unmappable) or `unknown` (indeterminate). Omitted keys are absent in this snapshot. An options template can advertise only sampling. A data template can advertise sampling from a matching active options scope. Refresh the snapshot if that availability changes. A supported field may still be absent or ambiguous in a particular row.

Scope snapshots to the envelope's exporter, session, domain, template ID and revision. Retire them with their template or options scope. Never let a delayed snapshot overwrite a newer revision. With uncertain ordering, report unknown capability until refreshed. No capability grants authorization.

## Replay, ordering and expiry

- For ordinary events, use exporter, session, domain, export time, sequence, Set index and record index as the replay key. Compare normalized contents including template ID and revision, excluding receipt time. Preserve these fields on retries. While the key is retained, count an identical replay once. For the same key with conflicting content keep the first, flag a conflict and exclude the later event. Never merge solely on a five-tuple. UDP can lose or duplicate messages and this key cannot guarantee global uniqueness.
- Keep deduplication state scoped to retained data and recover it with the history. Use flow end as observation time, falling back to start then export time with the chosen source visible. Keep collection lag separate. Accept reordered events within the allowed horizon and update the original bucket once. Never decode an old packet against an uncertain new template. A sequence gap, wrap or clock jump alone proves neither restart nor loss.
- Apply the approved expiry and clock-skew policy before insertion or replay. Reject expired or implausibly future observations. Never extend lifetime on retry. The current proposal caps identifiable history at 24 hours from observation, with no authorization for live retention here.

## Shared synthetic cases

[valid.jsonl](valid.jsonl) is a stream of individually valid rows. For a synthetic replay exercise, use a fixed clock just after the last receipt and keep the whole sample in the retention horizon.

| Lines | Expected behavior |
| --- | --- |
| 1–2 | Template 256 revision 1 and IPv4 flow with a counter above JavaScript's safe range, VLAN zero, direct sampling and NAT evidence. |
| 3–5 | Options capability, replacement revision and IPv6 flow with scoped sampling and a uint64 maximum total. No delta is implied. |
| 6–8 | Late arrival, an observed zero, absent fields, unsupported port and unknown sampling. Preserve distinctions in downstream responses. |
| 9–10 | Upper bounds, equal start/end, separate totals and deltas, then another session. A new session is a new identity. |
| 11 | Replay of line 2 with later receipt. Even after replacement, retain its original revision and count it once. |

The stream contains four capability snapshots and seven flow rows, yielding six unique flows under the replay policy. [invalid.json](invalid.json) contains independent objects with a `row`, human-readable `reason` and expected checker `error`. Feed each row separately. Tests also exercise malformed framing, escaped duplicate keys, redacted failures, schema vocabulary and all four counter boundaries.
