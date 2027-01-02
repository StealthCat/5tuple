# The service sees off before the next opt-in: contract, version 1, revision 2

For [issue 266](https://github.com/StealthCat/5tuple/issues/266), from the [design](https://github.com/StealthCat/5tuple/issues/266#issuecomment-8315201245) and the [lead's decisions](https://github.com/StealthCat/5tuple/issues/266#issuecomment-8315314005). Cases: [`off-v1.json`](off-v1.json). All records, tokens and attempts are made up. Revision 1 is commit `14a664b`, and [what changed](#changed-in-revision-2) is at the end.

**Fixtures only. Nothing here is implemented. For disposable labs with synthetic data only.** All other files in this folder stay valid and unchanged, among them [`PROOF.md`](PROOF.md) with its 30 and 150 seconds.

**The fault:** the grant service follows an opt-in only if it has seen "off" before. It looks every 100 ms. An `enable` right after a `disable` can replace off before that. The service then refuses the opt-in, and can never confirm its drain.

**The change:** before `enable` writes anything, it asks the service once whether it sees exactly this off record now.

## Question and answer
Same connection, certificates, exact comparison and end of stream as in `wire-v2.json`.

| Role | Question | Answer |
|---|---|---|
| `enable` | `5tuple-off 1 ATTEMPT HASH` | `5tuple-clear 1 ATTEMPT HASH` |

- **ATTEMPT:** 32 hex digits, new for every question. The answer repeats it.
- **HASH:** SHA-256 over the line of the off record, with its line ending. 64 hex digits, lower case.
- **Only `enable` may ask.** It uses the one place that it already has. All other roles get no byte.
- **Only the exact answer with the orderly end of the stream counts,** and only within 1 second in all. Everything else means no. A refusal is an end without a byte.
- **Sizes:** the question has 111 bytes, the answer 113. The limit stays 128 for both.
- **One connection, at most one answer.** More bytes in the same TLS record as the question: refused. In a later record: not read.
- **The wire test stays strict:** `all_questions` is the complete list for every role, from `wire-v2.json`, `proof-v1.json` and this file together. A question that is missing or not listed fails.

## When the service says yes
It looks at both folders for this question. Under the same lock, **all of this** must hold:

1. The record is a valid off record, and its hash is the one in the question.
2. The live folder is sound, and nothing but `admission.lock` is in it.
3. No API answer is under way, also none that will be refused.
4. No API answer has ended uncertainly since the service started.

**The same look makes the service ready** to follow the next preparation. So there is no moment between the yes and that.

**What a yes does not mean:**
- **It permits nothing,** neither detail, storing nor promotion. It is no drain and no proof of deletion.
- **It does not last.** Whatever changes afterwards is caught by step 2.
- **It does not show that both see the same live folder.** If the service kept an old one, step 4 refuses. See the scenario with `LIMIT`.
- **It starts no time limit.** The 150 s begin in step 4, as before. The question needs no clock.

## What `enable` does
**New step 1a,** after all checks of step 1 and before step 2. `enable` has given the admission lock back and holds no lock while it asks.

- **With the exact yes:** it goes on. Step 2 **still compares** the whole record and the live folder under the record lock.
- **Without it:** it ends with an error and has written nothing: no record, no live folder, no policy. It does not ask again.
- **The message** says that this attempt has prepared nothing, and that the operator must look at the state again before another `enable`, because somebody else may have changed it. It does not say that storage is off, and names no hash or token.
- **A repeat** is a new `enable`, started by a person. It begins with step 1.

**A passing no is possible,** if the API asks something in that moment. Off stays, and the next `enable` works.

**Run only one `enable` at a time.** The role has one place. A second `enable` that is already past step 1 can hold it with its question while the first one needs it:

| The first is in | It ends with | New policy row that is on | Grant |
|---|---|---|---|
| Step 4 | `not confirmed` | none | none |
| Step 8 | `DETAIL MAY BE ACTIVE` | one | **active** |

The second is refused and has written nothing, so there is never more than one grant. Both results of the first need an explicit `disable`. There is no retry and no further place for this.

**`disable`, expiry, deletion and drain never ask this** and do not wait for it. See `independence`.

**Mixed versions:** an old service gives no byte to this question, so a new `enable` stops in step 1a. An old `enable` behaves as today.

## Three cases without a confirmed drain
The question cannot help in these cases. In all three nothing is permitted, and `disable` reports two separate results: `deletion_confirmed` true and `access_fenced` **false**. A repeated `disable` reports the same.

| | What happened | Why there is no drain |
|---|---|---|
| **A** | `enable` was killed after step 2 or 3, and the withdrawal came before the service looked | The service never saw this preparation |
| **B** | The service was replaced after step 2 | The new one never saw off |
| **C** | A temporary file, an unknown file or a preparation is in the live folder, although the record says off. Step 2 or step 1 of `enable` refuses and writes nothing | Nobody can say where it came from, and off names no grant to ask about |

**In case C, an empty withdrawal marker is different.** If everything else says off, it only repeats that. `disable` confirms both results and clears it, and the next `enable` works.

**The service must never invent a drain here.** That it has permitted nothing so far is no reason, and neither is a finished deletion.

**Replace the lab in A, B and C.** Repeating `disable` does not help: keep the lab closed, and make new folders and a new database. In case A, if the service did look once, the drain is confirmed and the lab stays usable.

**There is no repair by hand.** An empty folder proves no drain, whoever emptied it.

If nobody knows which case it is, repeat `disable` once, with the same service running and reachable and no API answer open. If it still does not confirm the drain, replace the lab.

## The file

| Part | Content |
|---|---|
| `records` | Three off records. O2 differs from O1 only in the token, O3 only in the time |
| `questions` | What the service gets while it sees O1 and an empty live folder. Each is also sent by the four other roles, which never get a byte |
| `answers` | What `enable` gets back after asking for O1, and whether it counts |
| `scenarios` | Steps for the service, see below |
| `folder_cases` | One change to a folder with O1, made after the service started, or before if `from_the_start`. Each is asked with the hash of O1 and, if the record has another content, also with the hash of that |
| `enable_cases` | The real `enable` with a database. `asked` counts this question, `policy_on_rows_added` the new policy rows that turn storage on |
| `independence` | `disable` while the question cannot be answered |

**Steps** mean the same as in the [README](README.md) and `PROOF.md`. Every scenario begins with the record `off O1` and an empty live folder. Different or new:

| Step | Meaning |
|---|---|
| `off s O1` | `enable` asks `5tuple-off` with the hash of O1 |
| `record off O2` | The record now holds this off record |
| `live grant A` | Before it, a service that follows A gets both proofs, as in the older scenarios |
| `refusing s x`, `refused x` | The service has decided to refuse the API question `x`, and sends that only later |
| `detail s` | The API asks, and completes an answer that permits |
| `split` | The service keeps the old live folder. Everyone else has a new, empty one |
| `issue s` | `enable` asks for a challenge of phase off, for A |

**`asleep s` is what makes the fault certain without any waiting:** the service looks only when it is asked. The scenario "the same without the question: the fault of today" fails that way on the present code every time.

**Controls:** `without` names a rule that is taken away, and the rule's text says what happens instead. `wrong_step` is the first step, counted from 0, whose answer must then be wrong. Every rule has at least one control. In `enable_cases`, `expect` says what must then go wrong.

**Cases marked `only_as`** need root, or must not run as root. A test report names them as skipped otherwise.

## Changed in revision 2
After the [review of the order](https://github.com/StealthCat/5tuple/issues/266#issuecomment-8315860624) and the [lead's decision](https://github.com/StealthCat/5tuple/issues/266#issuecomment-8315885449). Only `enable_cases` and this text changed. Questions, answers, roles, rules, scenarios and folder cases are the same.

- **"Something appears in the live folder"** is now four cases. Only the empty marker allows another opt-in after `disable`. The other three are the new case C.
- **Two cases with a second `enable`** that holds the place during step 4 or step 8 of the first. The case "two enable ask at the same moment" now allows for them.
