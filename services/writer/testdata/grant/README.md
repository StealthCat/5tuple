# Live grant: contract and test cases, version 2

Synthetic cases for [issue 171](https://github.com/StealthCat/5tuple/issues/171). All tokens, times and IDs are made up. There are no keys, certificates, addresses or host IDs.

**For disposable labs with synthetic data only.** Test identities are made inside the test and deleted afterwards, also when it fails or is interrupted. **A hard kill (SIGKILL) skips every cleanup in the program itself.** So a second program, which notices that the first has ended, must delete the keys too, and a test must check that nothing is left.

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

**Tested with this file:** a small reference program agrees with every record, identity, place, revision, time and service case. Every service control fails at the step that is named, **counted from 0**. Small models confirm the controls of the policy races and of the order around a lost answer. This says nothing about a product, TLS or ClickHouse.

**Changed after the [review](https://github.com/StealthCat/5tuple/issues/44#issuecomment-8291990865) of `5783663`:** no expected result of an earlier case. Two controls of `policy_on_races` moved to a situation where they can fail. New are four service cases, the certificate of the service, all time limits, an old `off` record, changed limits, late deletions and early expiry.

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
- **Marker:** a file named `withdrawn-<13 digits>`. It counts more than any record.
  - **If there is a `detail.json`, it is renamed.** So the marker still holds the line, and names the generation.
  - **If there is none, an empty file is created.** It names no generation.
  - Two markers that disagree leave the generation unknown. Any other name that starts with `withdrawn-` means a damaged folder: nothing is allowed.
- **`off` is current** only if every opt-in in the policy table began before its withdrawal time, and the newest policy is off and unique. An older one proves nothing, see `off_rules` in `commands-v2.json`.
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
- **Every client checks the service** in the same way: directly from the issuer in `server_ca`, exactly the one DNS name `grant`, for servers only, and valid now. See `server_identities`.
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

- **An answer counts only** if it has exactly these bytes, followed by the orderly end of the stream. **All of it together has 1 second,** from the start of the name lookup, or less if the caller has less. The service's own limits never extend that.
- **Everything else means no.** A refusal is the end of the stream without any bytes. There is no retry inside a question and no stored answer.
- **These answers need no completion** and cannot block the drain. Only the API's answers can.
- **Revisions:** `wire-v1.json` still says which numbers can be read, up to 2^64 - 1. But only 1 to 2^63 - 1 may ever be allowed, by the service and by the API. See `api_revisions`.
- **The API has 45 seconds** from admission, which is before the files are read, until its completion has arrived. Bytes do not extend that, and no other limit of the API gets longer because of it. After that the answer counts as lost, and a later completion changes nothing.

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
| `record …`, `live …` | The file now holds this line. `live …` also removes markers, `live marker` turns the file into one. **Only `live beside A` leaves the marker,** and writes grant A next to it |
| `lock`, `unlock` | `disable` tries to get the exclusive admission lock, or releases it |
| `allow s x`, `complete x`, `lose x`, `complete-wrong x` | An API answer named `x` goes out, and how it ends |
| `allow-slow s x`, `answer x` | The service has read the files, and sends the answer only later |
| `ready`, `serving`, `store`, `promote`, `drained` | The question with this answer, for the grant named last. For `ready`, its preparation ID |
| `split s` | The service keeps the old live folder, everyone else has a new, identical one |
| `copy s` | A second environment with its own copies and its own service. `copy` at the end: only there |
| `foreign-owner` | A neighbour holds the lock on the live folder |

**An API answer that did not end with its own completion** keeps the admission lock until the service exits. Its place becomes free, **in this order:**
1. The first lost answer's lock becomes the latch.
2. The lock of every later one is closed.
3. The place is free.

So 10,000 losses leave one descriptor and no task, and nobody gets the exclusive lock in between. Only the end of the process clears the latch: no completion, withdrawal or new opt-in does.

**Every descriptor of the service is close-on-exec,** or a child process would keep its lock after it is gone.

## `enable` and `disable`
- **`enable` holds no lock while it asks the service,** and never goes on after a failure. It compares revision, start and all three limits with the database after step 5 and once more right before step 7. From step 6 on, every failure is reported as "detail may be active".
- **The highest revision of an opt-in is 2^63 - 1.** So a withdrawal always has a higher one left.
- **`disable` closes first:** the marker in the live folder needs no lock. Then it waits at most 1 second for the record lock, or puts a marker there too. Only after that does it read keys, or use the database or the service.
- **The earliest known request counts,** from the record, the live folder or the operator, also on a retry. If the live folder should have shown something and does not, an earlier request may be lost, so the deadline is `unproven`. See `withdrawal_time`.
- **Drain: 60 seconds for everything together:** the exclusive lock on `admission.lock`, one question, and the check that the withdrawal, the generation and the lock file are still the same.
- **Already off:** `disable` still takes that lock, within the same 60 seconds, and looks whether `off` is current. If it is older than the last opt-in, `access_fenced` is false, and the record becomes `withdrawn` without a generation. A free lock alone proves nothing, because the service may have died.
- **The marker in the live folder is volatile,** so `request_recorded` stays false if nothing could be written to the record's folder.
- **`-fresh-lab`:** only for a test harness that has just made all folders and the database itself. It replaces nothing but the drain of a grant that never existed, and only if record, live folder, policy and all seven tables are empty. **The flag and the empty contents prove nothing:** a restored, empty target looks the same. The evidence is that the harness made them, so nobody else may use the flag, and it is no way out of a failed recovery.
- **`disable-durable`** has neither the live folder nor keys. It never confirms the fence and always ends with an error.

## Writes
- **The writer belongs to one generation** from its start to its end. If the record names another one, the writer ends, and its queue with it.
- **It starts by discarding:** it reads and drops everything from its start on, until it sees a new enough run of `maintain`, and then for 60 more seconds. It never pauses, because then old rows would wait in the socket.
- **Each insert carries the policy condition:** the newest revision is unique, on, and the one of this generation, with its start and its three limits.
- **Every other statement that changes rows cannot carry a condition.** A free query ID does not help against one that the database has not read completely, and no waiting time does. So it runs in a database session whose name comes from the newest opt-in, and **a new opt-in asks for every old session by name before it takes any row:**
  - `enable` asks for its own account after step 4, `maintain` for its own before its first promotion and after every restart, then also for the active name.
  - Only 372 means that no old statement can come through any more. After a complete 200 comes exactly one second question, which must give 372. **373 at any point, a second 200, any other answer or none ends this attempt.** A later attempt is a new one: it reads the record, the policy and all names again.
  - **Expiry and every purge have their own name.** So they go on while an old promotion is held. If one of them is held itself, the run fails and says so.
  - **At most 100 opt-ins, and one limit of 5 seconds for all questions together.** `maintain` can check a history of 100, but `enable` refuses to add number 101. An empty or incomplete list of names stops the opt-in too. The policy table never shrinks, so a lab ends after 100 opt-ins.
  - **A complete list does not prove that the database was never restored.** That needs the separate evidence of a fresh lab.
  - Two old programs can share a name. So each also sets a random parameter in its session, and its statement cannot run without it. Opening the name again does not bring that back.
  - See `deletion_session`, `session_answers`, `late_deletions`, `held_deletions`, `session_rules` and `policy_history`.
- **The writer needs a run of its own opt-in,** later than every run that it found at its first permission, also in the future. Until it sees one, it waits and discards without a limit, as long as its checks succeed. So a cold start works without any run, or with only an old or a future one.
- **From that run on, it ends when the newest run is 5 minutes old,** also if the clock is set back. It never goes back to waiting. See `first_run`.
- **Only one `maintain` promotes.** It holds a lock on the folder of the record, which it has anyway. **The lock alone permits nothing:** a killed holder can leave a statement in the database, so asking for the old and active names comes first. See `one_maintain`.
- **`maintain` deletes first.** It asks before each statement that moves or adds rows, and never for expiry.
- **Expiry is 5 minutes early in every table,** also for rows that were never promoted or counted, and also without the service.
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
