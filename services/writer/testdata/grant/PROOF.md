# Proof that expiry ran during an opt-in: contract, version 1, revision 4

For [issue 171](https://github.com/StealthCat/5tuple/issues/171), from the [approved design](https://github.com/StealthCat/5tuple/issues/171#issuecomment-8296257223). Cases: [`proof-v1.json`](proof-v1.json). All IDs, times and tokens are made up. Revision 1 is commit `54e9948`, revision 2 is `03f0fb4`, revision 3 is `d9bb500`. [What changed](#changed-in-revision-4) is at the end.

**Fixtures only. Nothing here is implemented. For disposable labs with synthetic data only.** The [contract of version 2](README.md) and all its files stay valid and unchanged. This adds conditions to an opt-in and takes none away.

> **What a proof does not show:** that `maintain` tells the truth, that anything was physically deleted, or that expiry goes on afterwards. A faulty or lying `maintain` can answer correctly without deleting anything, and somebody else may have removed the rows that it should have deleted. A copied database folder can have the same database ID. So a proof never counts as a maintenance run, no output may call expiry or a deletion verified because of it, and the first full run after the opt-in and all tests of withdrawal, physical expiry and restore stay required.

## Order
An opt-in needs two phases, each with its own challenge: **off** before the policy is turned on, **on** before the grant.

1. `enable` asks `5tuple-prepared`, as in step 4 today. **With its first yes, the service's 150 s begin.** Without that yes, it issues nothing.
2. `enable` notes its own clock. Then it reads the database's time and ID and the policy, calculates the binding, and has the service **issue** a challenge.
3. `maintain` does its ordinary expiry first, and asks nobody for that. Only if the record says `prepared` and no other `maintain` has the lock, it **fetches** the challenge, which is handed out once.
4. `maintain` then begins a separate [sweep](#sweep). It reads the ID and the policy itself, before and after, and **proves** with the binding that it calculated. Nobody tells it the expected one.
5. `enable` asks once a second. `pending` uses nothing up. The first `consumed` uses the challenge up.
6. After phase off, `enable` turns the policy on and **reads that the row is there** before it calculates the binding of phase on and asks for it. After phase on, it publishes the grant: first the live folder, then the record.

`enable` in the file lists each step and what a failure there means. There is no way around the exchange.

## Questions and answers
Same connection, certificates, exact comparison and end of stream as in `wire-v2.json`. A refusal is an end without a byte. `A` is the attempt, 32 hex digits. All other values are 64. Only lower case.

| Role | Question | Answer |
|---|---|---|
| `enable` | `5tuple-issue 2 A off\|on PREPARATION BINDING` | `5tuple-issued 2 A CHALLENGE` |
| `maintain` | `5tuple-fetch 2 A PREPARATION` | `5tuple-fetched 2 A off\|on CHALLENGE` |
| `maintain` | `5tuple-prove 2 A CHALLENGE BINDING` | `5tuple-proved 2 A CHALLENGE` |
| `enable` | `5tuple-consume 2 A CHALLENGE` | `5tuple-consumed 2 A CHALLENGE` or `5tuple-pending 2 A CHALLENGE` |

- **Here, A is new for every question,** as before. It only ties the answer to its question. PREPARATION names the opt-in.
- **Sizes:** the longest question has 182 bytes and the longest answer 119.
- **The service reads at most 128 bytes.** Only if they begin with one of these four names and ` 2 `, and this role may ask that, it reads up to 256. So an older question without an end is refused at 128 bytes, also from `enable` and `maintain`. See `reads`. Answers stay at 128.
- **No new place:** `enable` and `maintain` use the one that each already has. 16 in all. Nobody keeps a connection open while waiting, and nothing is queued.

**What is hashed,** each SHA-256 over one line with its line ending:

```
5tuple-database 1 <serverUUID(), lower case>
5tuple-binding 1 <hash of the database> <PREPARATION> off <newest revision> <number of policy rows>
5tuple-binding 1 <hash of the database> <PREPARATION> on <revision> <start in ms> <raw hours> <hourly days> <daily days>
5tuple-challenge 1 <lifetime> <serial number> off|on <PREPARATION> <BINDING>
```

`lifetime` is 128 random bits that the service makes at its start, and keeps in memory only. Nothing of this is logged or written anywhere.

**To the service, a binding is only a hash.** It sees that both are equal, not what they say. If both clients make the same mistake, it accepts, see the `FAILING CONTROL`.

## Limits
Exactly 30 s or 150 s is too late, everywhere. Nothing renews a limit.

- **30 s for a challenge,** from its issue: fetch, proof, consumption, and for phase on also the moment when the service itself sees the grant in **both** folders.
- **30 s from phase off to phase on.** At the **first** consumption of a phase off, the service remembers when that challenge was **issued**. From then on "policy on" may be under way, also if the reply was lost. Nothing moves that time in this attempt. Less than 30 s after it, the service still issues phase on, or a new phase off after a lost reply. **The proof of phase on must be accepted within these same 30 s too.** So both sweeps and "policy on" have to fit into them. After that it issues neither and accepts no such proof, and only `disable` leads on.
  - A proof in time renews nothing. Consumption and grant still need the 30 s of their own challenge and the 150 s, and may come after the 30 s from phase off.
- **150 s in all for one attempt,** counted twice:
  - **The service** notes its clock before it sends its first yes to `5tuple-prepared`. Nothing moves that start: no lost, late or repeated answer, no refused question, no other challenge, and no later look at the folders. A new attempt needs its own yes.
  - **`enable`** starts after it has received that yes, before its first question to the database in step 4a. It looks at its clock in every step until the answer of step 8.
  - **So the service never ends after `enable`,** but it may end earlier. A grant that the service first sees after the 150 s of `enable` is always refused.
  - **A grant that the service saw in time stays active,** also if the answer of step 8 comes too late or not at all. `enable` then says `detail may be active, run disable now`, never success, and does not ask again.
- **The clock** is `CLOCK_BOOTTIME`, which goes on while the host sleeps. If it cannot be read, the answer is a refusal. **At every look, the service reads the record first, then the live folder, then the clock.** If it read the clock first, a pause could make a late grant look early. If it read the live folder first, a pause could make a good opt-in look out of order.
- **For a proof it reads the clock once more,** last of all before it accepts, and checks every limit with that time. So a service that is held up in between accepts nothing late.
- **1 s** for one question, as before.

## States in the service
One challenge at most, in memory. `rules` in the file names every rule.

| From | To | When |
|---|---|---|
| none, or any | issued | `issue` for the preparation that the service follows, step 4 was answered with yes, both folders hold it, and there is time left. Phase on also needs phase off, see below |
| issued | fetched | the first `fetch` |
| fetched | proved | `prove` with the right binding |
| fetched | ended | `prove` with any other binding, or for phase on 30 s or more after the issue of the first consumed phase off. Then `consume` is refused |
| proved | consumed | `consume`. In phase on, this gives the permission to go from `prepared` to `enabled` |
| any | ended | 30 s or 150 s are over, a newer challenge, the end of the attempt, or the end of the service |

- **Phase on** needs the **newest** challenge of phase off to be consumed, and the 30 s from the first consumed one not to be over. A new one undoes the one before, also if that was consumed, but gives no more time. After phase on has begun, there is no phase off any more.
- **The same proof again** is refused and changes nothing, also if it comes late.
- **A refused `issue` changes nothing,** neither the challenge nor a permission.
- **A newer challenge takes the permission back.** Once the grant is active, no age matters any more.

**The folders may only go one way,** once both were `prepared`:

| Record | Live folder | Result |
|---|---|---|
| `prepared` | `prepared` | the exchange goes on, unless the live folder has already held the grant. Then the attempt is closed |
| `prepared` | grant | only with a valid permission. Then the service waits for the record |
| grant | grant | only with a valid permission. Then the grant is active |
| anything else, missing or unreadable | | the attempt is closed |

**Before both were `prepared`,** a folder that is missing or unreadable only means that the service waits. A grant closes the attempt then too.

**A closed attempt never comes back,** also if both folders say `prepared` again. Only a complete `disable` and a new opt-in lead on. The service still confirms its drain as before, because it saw this attempt from the beginning.

## When `enable` begins again, and when it ends
| What | Result |
|---|---|
| Step 4 refused, or no reply | Ends, as today |
| `pending` | Asks again after 1 s, with the same challenge |
| In 4a or 5a: refused, no reply, or 30 s over | Waits 1 s, then begins this step again, within the same 150 s. That needs **new** readings of the clock, the database's time and ID and the policy, a new challenge and a new sweep |
| In 4a, no reply to `consume` | As above, but it may have been consumed. So the first start of its own clock **and the first database time** stay the ones that count, for 4a, 5 and the condition in "policy on". Later readings move neither. When the 30 s are over, ends |
| In 5a, when the 30 s from phase off are over | The service refuses every phase on, issue and proof. Ends |
| "Policy on" was sent, whatever the reply | Never back to 4a, never phase off again, never sent again |
| Step 8 too late or without a reply | Ends. Detail may be active, `disable` now |
| `enable` or the service ends | Nothing is resumed or repeated. `disable` first |

## Policy on
The statement gets one more condition: the database's time is not before the one that was read in 4a, and less than 30 s after it. **After a lost reply to `consume` in 4a, that is the first reading,** however often it is read again: read at 0 and again at 20 s, a statement that starts at 32 s writes nothing. **The database takes the time when the statement starts,** so a slow one can still write its row later.

**Such a late row is a failed attempt.** `enable` sees its own clock and ends with `not confirmed`. Once its 30 s are over, the service refuses phase off, and for phase on both the issue and the proof. Nothing is stored, promoted or shown, and no other `enable` begins before `disable` has confirmed everything. `late_policy` has the row before, during and after `disable`, without a reply, and with restarts. **`disable` never confirms while such a statement can still end.**

**A row that comes 30 s or more after the issue of the first consumed phase off never leads to a grant, if `maintain` answers truthfully.** It proves phase on only after it has read the row, and then the service refuses. That holds whatever `enable` asks and when, also with a binding that it calculated in advance.

**If the database's clock is set back,** a statement that was held back can still get through. Then both limits of 30 s in `enable` and in the service still hold.

**Limit: the service cannot see the database.** It relies on `enable` for two things, and each has its `FAILING CONTROL`:
- **`enable` must not ask for phase on before it has read the row.** It could calculate the binding in advance.
- **`enable` must not ask for phase off again once "policy on" was sent.** While that statement still runs, `maintain` rightly reads off and proves it. The service refuses this once the 30 s are over. [A reviewer's test with a real database](https://github.com/StealthCat/5tuple/issues/171#issuecomment-8298159005) still ended with an active grant in revision 2.

**Within the 30 s the service notices neither,** and a `maintain` that reports falsely can still prove phase on without a row.

## Sweep
| Phase | Statements |
|---|---|
| off | Empties all seven activity tables. Drops partition `0` of `incoming`, `events`, `conflicts`, `hourly` and `daily`. Then all tables must have 0 rows |
| on | Drops the same five partitions. Then every due one, and finds none left |

- **Partition `0`** begins in 1970, so it is always due, and here it is empty. Dropping it tries the right without deleting anything. **Before the probes,** `maintain` looks at its usual list of partitions. If one of the five tables has rows in partition `0`, it sends no probe and stays silent. The ordinary expiry deletes such rows, as they are due. **These probes are only for the disposable labs of this contract.** Empty tables alone would prove no right at all.
- **Only with the rights that `maintain` already has.** Each of the twelve rights has its own case in both phases. **Not noticed:** a right to *empty* a table that is lost after phase off.
- **`maintain` stays silent** if anything failed or is unclear, if record and policy are not the same before and after, if the policy does not fit the phase, or if in phase on its revision or start is not the one in the `prepared` record. Otherwise both clients could agree on the same wrong row.
- **Sessions:** every deletion uses `5tuple-expiry-<newest opt-in>`, as today. **After an unclear deletion,** the database must first say that this old session has ended. Before that, `maintain` fetches no other challenge. **A `maintain` that has just started knows of no such deletion, so it asks for all old sessions of its account before its first fetch,** with the check that exists today. The first full run after the opt-in still asks again before the writer may store anything.
- **Nothing is written to the `maintenance` table.**

**Expiry and deletion never need this exchange,** see `independence`. While the record says `prepared`, `maintain` looks at it every second. Ordinary runs, a withdrawal and the program's end go on meanwhile: a sweep ends after 30 s at the latest, and a question after 1 s.

## Cleanup
- **The service** forgets challenge and permission at the next look after a withdrawal, and everything when it ends. Nothing is left on disk.
- **`disable`** works as before and needs nothing of this.
- **If the service was restarted during an attempt,** `disable` still turns everything off and deletes, but **nothing can ever confirm the drain**. The record stays `withdrawn`. Deleted data is no replacement for that, and this lab may not be used again. Throw it away: stop its programs, then remove its own containers, volumes, live folder, record folder and keys. A new lab gets new ones.
- **Tests** make their keys in memory or `/dev/shm`, as in the older contract, and check that none are left. Databases, volumes and folders are new for every test, and deleted afterwards.

## Proposed files, after the review
All in `services/writer/`, in later commits on this branch, without new privileges, roles, settings, mounts or packages:

| File | Change |
|---|---|
| `proof.go` | New: hashes, questions, and the part of `maintain` |
| `proof_linux.go` | New: states in the service, and the clock |
| `proof_linux_test.go` | New: every case, real connections, and a real database |
| `grant.go`, `grant_linux.go` | Four questions, their length, the start of the 150 s with the answer to `5tuple-prepared`, the clock after the folders, and the one way from `prepared` to `enabled` |
| `grant_commands.go`, `policy.go` | Steps 4a, 5a and the checks of time |
| `maintain.go`, `main.go` | Looks at the local record every second between runs, and the sweep for a proof |
| `grant_other.go` | Only if it needs the same names to compile |
| `README.md` | The new order, and the limitation above |

Tests that opt in today need a `maintain` that runs. `service-v2.json` stays as it is, its test then asks step 4 and proves both phases before each live grant.

## Changed in revision 4
After the [second reviewer's replay](https://github.com/StealthCat/5tuple/issues/171#issuecomment-8310012870) of `d9bb500`, as [decided by the lead](https://github.com/StealthCat/5tuple/issues/171#issuecomment-8310045143):

- **Phase on is also proved within the 30 s from phase off.** In revision 3 only its issue was. Asked at 29.6 s with a binding made in advance, a policy row of 34.4 s still led to a grant, up to just before 59.6 s.
- **The clock once more** before a proof is accepted. The scenarios have a new step for that, `pause_in_proof`: the service is held up for so many seconds after its look and the other checks, right before it reads that clock.
- **After a lost reply to `consume`,** the first database time counts for "policy on", not only the first start of the command's clock.
- **One old scenario has another result:** "second challenge of phase on after phase off is 30 s old", from step 13 on. All other old scenarios keep steps and results.
- **One old control has moved:** "150 s in all: proved after exactly 150 s" is now refused for two reasons, so a new scenario with a younger phase off tests the 150 s alone.
- **Unchanged:** questions, answers, hashes, roles, places, all limits and their lengths. No new message, and nothing new on disk.

## Changed in revision 3
After the reviews of `03f0fb4` by [#239](https://github.com/StealthCat/5tuple/issues/171#issuecomment-8298073800) and a [second reviewer](https://github.com/StealthCat/5tuple/issues/171#issuecomment-8298159005), as decided by the lead [here](https://github.com/StealthCat/5tuple/issues/171#issuecomment-8298126140) and [here](https://github.com/StealthCat/5tuple/issues/171#issuecomment-8298249267):

- **The service's 150 s begin with step 4,** not with the first challenge. Revision 2 could accept a grant that it first saw 150.9 s after `enable` had begun.
- **Step 8:** a grant that was active in time can still be active when `enable` ends. Revision 2 said that there is none.
- **The 30 s from phase off** count from the first consumed one. In revision 2, a new phase off renewed them, and a late policy row could still lead to a grant. What the service cannot see within the 30 s is a new `FAILING CONTROL`.
- **Long cases:** in the cases of the 150 s, the early phase off now stays unconsumed.
- **Folders:** no way back from the live grant to `prepared`, and the order of reading. Before both are `prepared`, an unreadable folder closes nothing.
- **`maintain`:** asks for old sessions at every start, and looks at partition `0` before the probes.
- **`enable`:** waits 1 s before it begins a step again.
- **Unchanged:** questions, answers, hashes, roles, places and all limits. No new message, and nothing new on disk.

## Tested with these files
- **A reference program** agrees with every frame, hash and scenario. Every control fails at the step that is named, counted from 0. For each limit and each question, accepting exactly 30 s or 150 s makes at least one scenario fail. So does each of 21 deliberately wrong services. One of them lacks only the new check of the proof.
- **60,000 random opt-ins** in that program, with an `enable` that asks anything at any time and a truthful `maintain`: no grant for a row that came 30 s late or later. Without the new check there were 28. This is evidence from a model only.
- **A separate throwaway version in Go,** put into the service of `f4cb73a`, agrees with all scenarios and controls too, and with every case of `service-v2.json`. There, its test asks step 4 and proves both phases before each live grant.
- **ClickHouse 25.8.33.6, with empty tables:** tested for revision 2, each of the twelve missing rights makes exactly its own statement fail. Both existing accounts can read the ID and the time. The condition in "policy on" refuses at 30 s, and a statement that started at 28.5 s and ran for 3 s was written. For revision 4, with readings at 0 and 20 s and a statement at 32 s: with the first reading nothing is written, with the second one the row is.

**Not tested here:** `begin_again`, `enable_cases`, `late_policy`, `independence`, `after_opt_in`, and everything in `sweep` except the rights, are requirements only. That includes the look at partition `0` and the sessions at the start of `maintain`. Not tested either: the new questions over TLS, a host that really sleeps, and two processes. Nothing was tested in a combined stack.
