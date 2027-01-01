# Offline recovery rehearsal

**Synthetic fixtures only. Keep readers and ingestion off.** Exit zero means that
the offline aggregate file passed the v1 checks. It never authorizes access.
This command cannot restore a deployed instance. The writer and summary adapters,
real change capture, independent trust service, schema and permission proof,
fresh bootstrap and loopback acceptance remain prerequisites for release.

## Run in a disposable checkout

Use Go from the root Dockerfile, Python 3.11 or newer and GnuPG 2.4. The
examples use a private local scratch filesystem, no services or network.

```sh
umask 077
go test -race -count=1 ./ops/recovery/...
(
  set -eu
  lab=$(mktemp -d)
  trap 'rm -f -- "$lab/reconcile" && rmdir -- "$lab"' EXIT
  go build -o "$lab/reconcile" ./ops/recovery/cmd/reconcile
  python3 ops/recovery/rehearse.py "$lab/reconcile"
)
```

The fixture controller makes fresh private directories and a random passphrase
in memory. It supplies the passphrase over stdin to GnuPG with caching disabled
and uses a disposable home. It encrypts a generated manifest with AES256, removes
the plaintext, rejects a wrong key and a truncated ciphertext, decrypts in
isolation and invokes the verifier. It simulates a partial migration by planting
an incomplete target. Rollback decrypts the original archive again into fresh
scratch and verifies a new target against the same independent evidence.
The test checks the exact two surviving rows, the sole output filename and,
on POSIX, private directory and file modes. TemporaryDirectory removes only
the directories it created on exit. After a hard interruption, keep any
remaining test directories offline and discard the entire disposable workspace.
Never reuse a failed target or remove a lock to bypass a refusal.

For an independent controller using its own private synthetic directories,
the equivalent individual commands are below. Use a new GnuPG home, a fresh
passphrase from the separate test controller and interactive pinentry. Do not
put the key in argv, the archive, the record, the checkpoint or the target.
Stop on any nonzero exit and discard partial output.

```sh
set -eu
umask 077
gpg --no-options --homedir "$lab/keyring" --no-symkey-cache --cipher-algo AES256 \
    --symmetric --output "$lab/archive/fixture.gpg" "$lab/export/manifest.json"
gpg --no-options --homedir "$lab/keyring" --no-symkey-cache \
    --decrypt --output "$lab/scratch/manifest.json" "$lab/archive/fixture.gpg"
"$lab/reconcile" --target "$lab/new" --backup "$lab/scratch/manifest.json" \
    --changes "$journal/changes.jsonl" --checkpoint "$controller/CURRENT"
```

## Fixture contract

Use regular files up to 8 MiB each in private, stable directories. The
controller must hold the current checkpoint outside both mutable domains,
freeze updates during verification and know each input's provenance. The
verifier refuses a checkpoint beside the journal or manifest. A distinct
directory alone cannot prove independence. Never regenerate CURRENT by
hashing files offered for restore. Without independent evidence of currency,
stop. The laboratory controller is a stand-in and does not protect against a
rollback of the controller itself.

The [executable example](../../ops/recovery/rehearse.py) generates all three
inputs. Use UTF-8 JSON, exact field names, no extensions, no duplicate keys
and UTC whole seconds in the form `2027-01-01T00:00:00Z`.

* All three formats carry `version` (1), `source`, `generation` and
  `start_revision`. Use only synthetic opaque IDs matching
  `[a-z][a-z0-9_-]{0,31}` for source, generation and gateway.
* The manifest adds `captured_utc`, `summary_seconds` (whole hours from 1 to
  720), `detail_seconds` (hourly aggregates only, whole days from 3 to 30),
  `detail_history` and `rows`. Raw and daily eligibility cannot be inferred.
  The trusted producer must supply every earlier applicable hourly limit
  since storage was last off, in replacement order, as objects with
  `seconds` (same bounds) and `replaced_utc` at or before capture.
  Use `[]` only when no earlier limits apply. Missing or null history is
  refused. The verifier cannot detect an omission by the trusted producer.
  Block store integration until the producer can prove completeness.
  Rows have
  `store`, `gateway`, `end_utc` and unsigned `count`. The producer must
  prove initial authorization, completeness and prior deletion before export.
  Only aggregate summary windows and elapsed hourly aggregates
  (`detail`) are represented. End times are exclusive. Reject duplicate
  store/gateway/end keys, partial hours and future rows. Omit the incomplete
  backup hour and all daily totals. Late arrivals can leave even elapsed
  hours incomplete. Report the full 24 hours before capture as at risk.
  Any future store restore must refuse events before the next UTC day
  after recovery to protect restored hours and avoid partial daily totals.
* The journal is one JSON object per line, including the final LF. An empty
  file is valid only at the starting revision. Each event adds consecutive
  `revision`, nondecreasing `effective_utc`, `scope` (summary, detail or
  both), `action` and `phase`. Use `retention` with `seconds`,
  `remove_gateway` or `add_gateway` with `gateway`, or `disable`, `enable`
  or `authorize_recovery` without either field.
* CURRENT adds `revision` and lowercase `manifest_sha256` and
  `changes_sha256` over the exact plaintext manifest and journal bytes.
  Escrow this evidence independently of the encrypted archive. Digest
  equality establishes consistency only relative to that trusted reference.

## Ordered changes and refusal

The [Append interface](../../ops/recovery/record.go) accepts the existing
journal path, manifest bytes, trusted checkpoint, change and a completion
verification flag. The controller must serialize each append and publication
of its returned checkpoint, including across processes. Start with a durable
empty journal. Each append takes an exclusive lock, checks the previous
record and syncs the new line before returning. Publish the resulting CURRENT
durably in the separate controller before proceeding. A stale lock, missing
revision, torn line, mismatch or interrupted publication blocks reconciliation.
Preserve the evidence for review. Never truncate the record or advance the
checkpoint to make it match.

Append and publish `intent` before changing storage. Restrictive intent binds
immediately even if the backend fails. The next event must resolve that exact
operation with `failed` or `complete`. Only a controller that has verified
completion can attest success. An unresolved change blocks the whole restore.
A grant takes effect no earlier than completion. No event opens a reader.
The production outage path must independently remain closed if recording fails.

For summaries, advance the expiry floor using the old limit up to each change,
the applicable limit at its effective time and the current limit at verification.
Never lower a floor. Disabling excludes that store's backup rows. Removing a
gateway excludes its own rows only. Neither re-enabling nor granting again
revives old rows. The 90-minute control survives a one-hour limit applied
40 minutes ago and subsequently extended. The window ending exactly at the
cutoff is excluded. A final clock and checkpoint check precedes publication.

For hourly totals, subtract one hour from the exclusive end and take
midnight UTC on that day. Exclude the row at or after that midnight plus
the shortest applicable limit. An earlier limit applies if the day began
at or before its replacement. Every backup day precedes the journal, so
all subsequent reductions bind those days even after failure or extension.

## Evidence and limits

One Windows rehearsal with Go 1.27.5 compiled to WebAssembly, Python 3.14.7
and GnuPG 2.4.9 took 0.470 seconds to decrypt and verify. Fixture files used
3,608 bytes at measurement, excluding the controller, tools and filesystem
overhead. The backup point was one hour before fixture start. The partial
hour, subsequent activity and daily totals are absent. These measurements
do not size a real restore. Budget separately for ciphertext, private staging,
the journal and two isolated outputs. Destroy test material at teardown.
Never keep an archive beyond seven days or the earliest included expiry or
withdrawal deadline.

Rebuild configuration from the approved release. Exclude raw events, accounts,
sessions, credentials, keys, logs, private filters, caches, identity and DNS.
Do not import database policies, gateways, migration state or old permissions.
Real recovery still needs independent schema, view and grant verification even
when migrations return success. Verify current policy on both stores before
any separate fresh bootstrap. Confirm old sessions fail and only permitted
controls survive restart. Neither this rehearsal nor its simulated interruption
proves database migration safety or permits a production restore.
