# Live grant: test cases, version 1

Synthetic cases for [issue 171](https://github.com/StealthCat/5tuple/issues/171), for review **before** anything is implemented. No program reads them yet. All tokens, times and IDs are made up. There are no keys, addresses or host IDs.

| File | What it fixes |
|---|---|
| `wire-v1.json` | Every byte of a question, an answer and a completion |
| `folders-v1.json` | Which pairs of record and live folder permit an answer |
| `witness-v1.json` | How `disable` proves that the grant service is alive after the drain |
| `withdrawal-v1.json` | When a withdrawal is complete, late writes, a query ID that is taken, a new opt-in, a new lab, a new lifetime |

**A case that is not listed as permitted is refused. If something is uncertain, details stay closed.**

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
