# Live grant: contract and test cases, version 2

Synthetic cases for [issue 171](https://github.com/StealthCat/5tuple/issues/171). All tokens, times and IDs are made up. There are no keys, certificates, addresses or host IDs.

**For disposable labs with synthetic data only.** Test identities are made inside the test and deleted afterwards, also when it fails or is interrupted.

**A case that is not listed as permitted is refused. If something is uncertain, details stay closed.**

| File | What it fixes |
|---|---|
| `record-v2.json` | Every form of the record, the generation that each one names, and markers |
| `wire-v2.json` | Roles, identities, the four new kinds of questions, limits and places |
| `service-v2.json` | What the grant service may answer, step by step |
| `commands-v2.json` | Policy revisions, `enable`, `disable`, and what they report |
| `writes-v2.json` | Code 216, late statements, and which part of `maintain` needs the service |
| `wire-v1.json` | **Still valid:** the API's question, answer and completion |
| `folders-v1.json` | **Still valid** for the API's answer. Only these lines count as before: `enabled`, `off`, `changing`, and `withdrawn` without a generation |
| `witness-v1.json`, `withdrawal-v1.json` | **Older design,** kept unchanged for its failing controls. See the end |

`control` names one rule to leave out, and what must then go wrong. If it does not, the test proves nothing. `FAILING CONTROL` marks a hole that stays open.

**Tested so far:** a small reference program agrees with every record, identity, place, revision and service case, and every service control fails at the step that is named. Nothing here was run against a product, real folders, TLS or ClickHouse.

## Record and live folder
The record keeps format version 1. The live folder holds the same bytes as the record, under the same name `detail.json`.

| State | New | Generation that a withdrawal asks about |
|---|---|---|
| `prepared` | Yes. It has the revision, start and token of the future grant, and `generation` | `generation`. It must be that of the line that `enabled` will have |
| `enabled` | | SHA-256 of the whole line with its line ending |
| `withdrawn` | It can have `generation`, kept from before | `generation`, or unknown |
| `off` | | None |
| `changing` | No longer written | Unknown. It never proves that nothing was allowed |

- **Preparation ID:** the SHA-256 of the whole `prepared` line.
- **Marker:** a file named `withdrawn-<13 digits>`. It is made by renaming `detail.json`, so its content still names the generation. It counts more than any record. An empty one, or two that disagree, leaves the generation unknown.
- **Empty live folder:** nothing in it but `admission.lock`.

## Roles
One service, `grant:9443`, on the existing internal network. TLS 1.3 only, no session is resumed.

| Role | Name in the certificate | May ask | Places |
|---|---|---|---|
| API | `urn:5tuple:lab:grant-client` | `5tuple-grant`, with its completion | 6 |
| `disable` | `urn:5tuple:lab:grant-disable` | `5tuple-drained` | 1 |
| `enable` | `urn:5tuple:lab:grant-enable` | `5tuple-prepared`, `5tuple-active` | 1 |
| Writer | `urn:5tuple:lab:grant-ingest` | `5tuple-store` | 1 |
| `maintain` | `urn:5tuple:lab:grant-maintain` | `5tuple-promote` | 1 |
| Not identified yet | | | 6 |

- **Each role has its own issuer.** Issuer, name and question are checked together. The certificate comes directly from that issuer, has exactly that one name, and serves only clients.
- **Each client has its own read-only folder** with `cert`, `key` and `server_ca`, read for every question. Without it, only the question fails.
- **The service** has `cert` and `key` in `/run/grant-server`, and one file with one issuer per role. It reads them once, at the start. A role without a valid file is refused. If two roles share an issuer, the service does not start.
- **16 places in all,** without borrowing or waiting. A connection moves from "not identified" to its role in one step, or is closed. A completion uses its own connection and needs no further place.

## Messages
`<question> 1 <attempt> <ID>` and a line ending. The attempt is 32 random hex digits, new every time. The answer repeats both values.

| Question | Answer | ID |
|---|---|---|
| `5tuple-drained` | `5tuple-witness` | Generation |
| `5tuple-prepared` | `5tuple-ready` | Preparation ID |
| `5tuple-active` | `5tuple-serving` | Generation |
| `5tuple-store` | `5tuple-storing` | Generation |
| `5tuple-promote` | `5tuple-promoting` | Generation |

- **An answer counts only** if it has exactly these bytes, followed by the orderly end of the stream, within 1 second from the start of the name lookup.
- **Everything else means no.** A refusal is the end of the stream without any bytes. There is no retry inside a question and no stored answer.
- **These answers need no completion** and cannot block the drain. Only the API's answers can.

## Service
The rules are in `service-v2.json`. In short, it answers for a grant only if it has seen everything from the start:

1. It gets the exclusive lock on the live folder itself, or it exits.
2. **After that,** it sees the record `off` and the live folder empty.
3. It sees the preparation, then exactly that grant, in both places.
4. After a withdrawal, a gap, another grant or an older record, it answers only the drain for this grant.

**Steps** run in order, and a last value `true` or `false` is the expected answer. After each change, every running service looks at both folders.

| Step | Meaning |
|---|---|
| `start s`, `kill s`, `see s` | The service starts, ends abruptly, or looks again. Without the lock on the folder, `see` is a new try to start |
| `asleep s` | It looks only when it is asked |
| `record …`, `live …` | The file now holds this line. `live empty` also removes markers, `live marker` turns the file into one |
| `lock`, `unlock` | `disable` tries to get the exclusive admission lock, or releases it |
| `allow s x`, `complete x`, `lose x`, `complete-wrong x` | An API answer named `x` goes out, and how it ends |
| `allow-slow s x`, `answer x` | The service has read the files, and sends the answer only later |
| `ready`, `serving`, `store`, `promote`, `drained` | The question with this answer, for the grant named last. For `ready`, its preparation ID |
| `split s` | The service keeps the old live folder, everyone else has a new, identical one |
| `copy s` | A second environment with its own copies and its own service. `copy` at the end: only there |
| `foreign-owner` | A neighbour holds the lock on the live folder |

**An API answer that did not end with its own completion** keeps the admission lock until the service exits. Its place becomes free.

## `enable` and `disable`
- **`enable` holds no lock while it asks,** and never goes on after a failure. From step 6 on, every failure is reported as "detail may be active".
- **The highest revision of an opt-in is 2^63 - 1.** So a withdrawal always has a higher one left.
- **`disable` closes first:** the marker in the live folder needs no lock. Then it waits at most 1 second for the record lock, or puts a marker there too. Only after that does it read keys, or use the database or the service.
- **Drain:** at most 60 seconds for the exclusive lock on `admission.lock`, then one question. Afterwards it checks again that the withdrawal, the generation and the lock file are still the same.
- **The marker in the live folder is volatile,** so `request_recorded` stays false if nothing could be written to the record's folder.
- **`-fresh-lab`:** only for a test harness that has just made all folders and the database itself. It replaces nothing but the drain of a grant that never existed, and only if record, live folder, policy and all seven tables are empty.
- **`disable-durable`** has neither the live folder nor keys. It never confirms the fence and always ends with an error.

## Writes
- **The writer belongs to one generation** from its start to its end. If the record names another one, the writer ends, and its queue with it.
- **Each insert carries the policy condition:** the newest revision is unique, on, and the one of this generation.
- **`maintain` deletes first.** It asks before each statement that moves or adds rows, and never for expiry.
- **A purge is verified** only after the policy is off, all three query IDs were free, the seven tables were emptied, all of that twice, and a final count of 0.

## Not covered
- **A copied or restored environment.** The messages cannot show that two exist.
- **Loss of the service** during an opt-in, or an answer without completion: the drain can then never be confirmed.
- **One statement per program** that was permitted just before can still run after the service has died. Only the purge deals with it.

---

# Version 1, older design

**These files are unchanged.** Where they differ from version 2, version 2 counts:

| Version 1 | Now |
|---|---|
| `witness-v1.json`: the files `ask` and `reply` | Replaced by `5tuple-drained`. **The case with `false_confirmation` shows why,** and must never be accepted |
| `withdrawal-v1.json`, `same_query_id`: two cases that are sent twice across a withdrawal | They mixed two situations. `writes-v2.json` has four: seen before sending (sent once), or only afterwards (sent twice, 0 rows) |
| `withdrawal-v1.json`, `enable`: the service "is a witness" before the opt-in | It must confirm this preparation, and later this grant |
| `withdrawal-v1.json`, `query_ids` | There is a third one, `5tuple-policy` |

| File | What it fixes |
|---|---|
| `wire-v1.json` | Every byte of a question, an answer and a completion |
| `folders-v1.json` | Which pairs of record and live folder permit an answer |
| `witness-v1.json` | How `disable` proves that the grant service is alive after the drain |
| `withdrawal-v1.json` | When a withdrawal is complete, late writes, a query ID that is taken, a new opt-in, a new lab, a new lifetime |

## Controls
`control` names one rule to leave out, and the wrong result that must then appear. If it does not appear, the test proves nothing.

## What was tested
`tested` says how far a case was tried. It never refers to the product, which does not exist yet.

| Value | Meaning |
|---|---|
| `scratch` | By the writer's owner, with throwaway programs |
| `independent, …` | By the reviewer of issue 44, with their own programs |
| `model only` | In a small model of the order of events |
| `no` | Not tested. The expected result is a requirement |

Two files have no such label:
- **`folders-v1.json`:** compared only with a small reference program. No real folder, owner or tmpfs was involved.
- **`witness-v1.json`:** every scenario and control ran in a small reference program with real file locks, in one process. The reviewer tested many of them across containers, but not these exact files.

## `wire-v1.json`
One connection carries one question and one answer. An allowed answer also needs the completion, sent by the API after it has released or discarded the data. The cases assume the right TLS identities and the right order. The end of the stream alone never counts.

`generation` is the SHA-256 of the record line with its line ending. Revisions go up to 2^64 - 1, so do not read them as floating-point numbers.

## `folders-v1.json`
`line` names an entry in `lines`, and `null` means that the file is missing. Not mentioned means normal: a regular file with mode 0644 in a folder with mode 0755, both of the service user, the live folder on tmpfs, and `admission.lock` present and free.

## `witness-v1.json`
After `disable` has the exclusive lock on `admission.lock`, it writes a line with a new random attempt and the grant to `ask`. The service answers with a read lock on one byte of `reply`. **Position:** the first 8 bytes of the line's SHA-256, big-endian, shifted right by 2. Positions are texts, because they do not fit into a floating-point number.

**Rules, by the names used in `control`:**

| Name | Rule |
|---|---|
| `single service` | One exclusive lock per live folder, kept until the process ends. Without it, a service does not serve |
| `fresh look after ownership` | Only what a service sees after it has that lock counts |
| `off seen first` | A witness has seen the record `off` and the live folder empty, and then this grant |
| `grant in the question` | It answers only for exactly that grant |
| `attempt in the question` | Every attempt has its own position |
| `admission lock` | `disable` asks only after every answer has ended |
| `latch` | After an uncertain end, the service keeps its admission lock until it exits |
| `active reply` | Only a reply to the question counts, never a lock that was there before |
| `position free before` | The position must be free before the question is written |
| `exact read lock` | Only a read lock on exactly this byte counts |
| `same file` | `reply` stays open, and the path must still lead to the same file afterwards |
| `old reply released` | The service releases its old reply before the next one |

**Steps** run in this order. `s1` and `s2` are services, `h1` and `h2` hosts with their own live folder and one shared record.

| Step | Meaning |
|---|---|
| `start s h` | Take the service lock, then look at the record and the folder |
| `look s h`, `own s` | The same in the wrong order: look first, get the lock later |
| `enable h A`, `see s` | Publish grant A. The service notices it |
| `allow s`, `complete`, `lose` | An answer goes out, is completed, or its connection ends without completion |
| `kill s` | The service process ends abruptly |
| `disable h` | Withdraw and wait for the exclusive lock |
| `allow2 s`, `complete2` | A second answer, with its own connection, question, lock and place. `complete2` completes **only that one**. It never releases the first one and never clears an uncertain end |
| `ask`, `ask-half` | Once it has the lock: check, then write the question, completely or only its first 60 bytes |
| `reply s` | The service reads the question and answers, if it may |
| `late s`, `reply-late s` | It reads now and answers later |
| `foreign read\|write exact\|two\|whole` | Another program locks that part of `reply` |
| `replace`, `remove` | `reply` becomes another file, or is gone |
| `again`, `judge` | Next attempt. Decide |

**`false_confirmation` marks a known hole.** A program that can open `reply` can imitate the answer, and a read-only mount is enough for that. Nothing may be implemented on this basis until only the service and `disable` can reach the file, or the answer is authenticated in another way.

## `withdrawal-v1.json`
- **`milestones`:** only all three together complete a withdrawal. `enable` then still needs everything under `enable`.
- **`enable`:** an old record and an old database, restored together, look exactly like a completed withdrawal. Only evidence from outside can tell.
- **`new_lab`:** `made_by_this_harness` is `null` if unknown. Empty contents never prove that a lab is new.
- **`new_lifetime`:** a changed boot ID never decides. The accepted case holds only for a disposable machine that the test started, owned and saw end. It says nothing about a real host.
- **`same_query_id`:** only ClickHouse's own code 216 allows sending the same statement again, for at most 1 second in total and within the time of the attempt. `sent` counts how often it is sent, and `null` leaves the number open.
