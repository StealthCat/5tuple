# Proof that expiry ran during an opt-in: contract, version 1, revision 2

For [issue 171](https://github.com/StealthCat/5tuple/issues/171), from the [approved design](https://github.com/StealthCat/5tuple/issues/171#issuecomment-8296257223). Cases: [`proof-v1.json`](proof-v1.json). All IDs, times and tokens are made up. Revision 1 is commit `54e9948`. [What changed](#changed-in-revision-2) is at the end.

**Fixtures only. Nothing here is implemented. For disposable labs with synthetic data only.** The [contract of version 2](README.md) and all its files stay valid and unchanged. This adds conditions to an opt-in and takes none away.

> **What a proof does not show:** that `maintain` tells the truth, that anything was physically deleted, or that expiry goes on afterwards. A faulty or lying `maintain` can answer correctly without deleting anything, and somebody else may have removed the rows that it should have deleted. A copied database folder can have the same database ID. So a proof never counts as a maintenance run, no output may call expiry or a deletion verified because of it, and the first full run after the opt-in and all tests of withdrawal, physical expiry and restore stay required.

## Order
An opt-in needs two phases, each with its own challenge: **off** before the policy is turned on, **on** before the grant.

1. `enable` notes its own clock. Then it reads the database's time and ID and the policy, calculates the binding, and has the service **issue** a challenge.
2. `maintain` does its ordinary expiry first, and asks nobody for that. Only if the record says `prepared` and no other `maintain` has the lock, it **fetches** the challenge, which is handed out once.
3. `maintain` then begins a separate [sweep](#sweep). It reads the ID and the policy itself, before and after, and **proves** with the binding that it calculated. Nobody tells it the expected one.
4. `enable` asks once a second. `pending` uses nothing up. The first `consumed` uses the challenge up.
5. After phase off, `enable` turns the policy on and **reads that the row is there** before it asks for phase on. After phase on, it publishes the grant: first the live folder, then the record.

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
- **30 s for phase off,** from its issue until the service issues phase on. So a policy row that comes too late leads nowhere, **also if `enable` asks anyway**.
- **150 s in all for one attempt.** `enable` starts them before its first question to the database in step 4a, and looks at them in every step until the answer of step 8. The service also counts for itself, from its first challenge. So it can still say yes when `enable` has to stop, never the other way round.
- **The clock** is `CLOCK_BOOTTIME`, which goes on while the host sleeps. If it cannot be read, the answer is a refusal. **The service reads it after both folders, at every look.** Otherwise a pause in between makes a late grant look early.
- **1 s** for one question, as before.

## States in the service
One challenge at most, in memory. `rules` in the file names every rule.

| From | To | When |
|---|---|---|
| none, or any | issued | `issue` for the preparation that the service follows, both folders hold it, and there is time left. Phase on also needs phase off, see below |
| issued | fetched | the first `fetch` |
| fetched | proved | `prove` with the right binding |
| fetched | ended | `prove` with any other binding |
| proved | consumed | `consume`. In phase on, this gives the permission to go from `prepared` to `enabled` |
| any | ended | 30 s or 150 s are over, a newer challenge, the end of the attempt, or the end of the service |

- **Phase on** needs the **newest** challenge of phase off to be consumed and less than 30 s old. A new one undoes the one before, also if that was consumed. After phase on has begun, there is no phase off any more.
- **A refused `issue` changes nothing,** neither the challenge nor a permission.
- **A newer challenge takes the permission back.** Once the grant is active, no age matters any more.

**The folders may only go one way,** once both were `prepared`:

| Record | Live folder | Result |
|---|---|---|
| `prepared` | `prepared` | the exchange goes on |
| `prepared` | grant | only with a valid permission. Then the service waits for the record |
| grant | grant | only with a valid permission. Then the grant is active |
| anything else, missing or unreadable | | the attempt is closed |

**A closed attempt never comes back,** also if both folders say `prepared` again. Only a complete `disable` and a new opt-in lead on. The service still confirms its drain as before, because it saw this attempt from the beginning.

## When `enable` begins again, and when it ends
| What | Result |
|---|---|
| `pending` | Asks again after 1 s, with the same challenge |
| In 4a or 5a: refused, no reply, or 30 s over | Begins this step again, within the same 150 s. That needs **new** readings of the clock, the database's time and ID and the policy, a new challenge and a new sweep |
| In 5a, when phase off is 30 s old | The service refuses every phase on. Ends |
| "Policy on" was sent, whatever the reply | Never back to 4a, never sent again |
| `enable` or the service ends | Nothing is resumed or repeated. `disable` first |

## Policy on
The statement gets one more condition: the database's time is not before the one that was read in 4a, and less than 30 s after it. **The database takes the time when the statement starts,** so a slow one can still write its row later.

**Such a late row is a failed attempt, never an authorization.** `enable` sees its own clock and ends with `not confirmed`, and the service refuses phase on. Nothing is stored, promoted or shown, and no other `enable` begins before `disable` has confirmed everything. `late_policy` has the row before, during and after `disable`, without a reply, and with restarts. **`disable` never confirms while such a statement can still end.**

**If the database's clock is set back,** a statement that was held back can still get through. Then both limits of 30 s in `enable` and in the service still hold.

**Limit:** the service cannot see the database. An `enable` that asks for phase on before the row is there is not noticed by it.

## Sweep
| Phase | Statements |
|---|---|
| off | Empties all seven activity tables. Drops partition `0` of `incoming`, `events`, `conflicts`, `hourly` and `daily`. Then all tables must have 0 rows |
| on | Drops the same five partitions. Then every due one, and finds none left |

- **Partition `0`** begins in 1970, so it is always due and always empty. Dropping it tries the right without deleting anything. Empty tables alone would prove no right at all.
- **Only with the rights that `maintain` already has.** Each of the twelve rights has its own case in both phases. **Not noticed:** a right to *empty* a table that is lost after phase off.
- **`maintain` stays silent** if anything failed or is unclear, if record and policy are not the same before and after, if the policy does not fit the phase, or if in phase on its revision or start is not the one in the `prepared` record. Otherwise both clients could agree on the same wrong row.
- **Sessions:** every deletion uses `5tuple-expiry-<newest opt-in>`, as today. **After an unclear deletion,** the database must first say that this old session has ended. Before that, `maintain` fetches no other challenge, and the first full run after the opt-in asks again before the writer may store anything.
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
| `grant.go`, `grant_linux.go` | Four questions, their length, the clock after the folders, and the one way from `prepared` to `enabled` |
| `grant_commands.go`, `policy.go` | Steps 4a, 5a and the checks of time |
| `maintain.go`, `main.go` | Looks at the local record every second between runs, and the sweep for a proof |
| `grant_other.go` | Only if it needs the same names to compile |
| `README.md` | The new order, and the limitation above |

Tests that opt in today need a `maintain` that runs. `service-v2.json` stays as it is, its test then proves both phases before each live grant.

## Changed in revision 2
After the reviews by the [lead](https://github.com/StealthCat/5tuple/issues/171#issuecomment-8297365493), [#239](https://github.com/StealthCat/5tuple/issues/171#issuecomment-8297541676) and a [second reviewer](https://github.com/StealthCat/5tuple/issues/171#issuecomment-8297568047), as [decided](https://github.com/StealthCat/5tuple/issues/171#issuecomment-8297597853):

- **New rules:** phase off has to be fresh, a new phase off undoes the old one, the clock after the folders, a refused grant stays refused, and any other change of the folders ends the attempt.
- **Different results:** three cases of the 150 s asked for phase on 130 s after phase off. That is refused now. They reach 150 s with a new phase off instead.
- **Corrected:** "a new attempt has its own 150 s" issued phase on with the binding of phase off.
- **New or exact:** the probes of the sweep, when `enable` begins again, its own 150 s, late policy rows, how much the service reads, and the throwing away of a lab.
- **Unchanged:** all frames and hashes that were valid before, and the limits.

## Tested with these files
- **A reference program** agrees with every frame, hash and scenario. Every control fails at the step that is named, counted from 0. For each limit and each question, accepting exactly 30 s or 150 s makes at least one scenario fail.
- **A separate throwaway version in Go,** put into the service of `f4cb73a`, agrees with all scenarios and controls too, and with every case of `service-v2.json`.
- **ClickHouse 25.8.33.6, with empty tables:** each of the twelve missing rights makes exactly its own statement fail. Both existing accounts can read the ID and the time. The condition in "policy on" refuses at 30 s, and a statement that started at 28.5 s and ran for 3 s was written.

**Not tested here:** `begin_again`, `enable_cases`, `late_policy`, `independence`, `after_opt_in`, and everything in `sweep` except the rights, are requirements only. Neither are the new questions over TLS, a host that really sleeps, and two processes. Nothing was tested in a combined stack.
