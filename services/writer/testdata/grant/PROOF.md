# Proof that expiry ran during an opt-in: contract, version 1

For [issue 171](https://github.com/StealthCat/5tuple/issues/171), from the [approved design](https://github.com/StealthCat/5tuple/issues/171#issuecomment-8296257223). Cases: [`proof-v1.json`](proof-v1.json). All IDs, times and tokens are made up.

**Fixtures only. Nothing here is implemented. For disposable labs with synthetic data only.** The [contract of version 2](README.md) and all its files stay valid and unchanged. This adds one condition to an opt-in and takes none away.

> **What a proof does not show:** that `maintain` tells the truth, that anything was physically deleted, that files can be deleted, or that expiry goes on afterwards. A faulty or lying `maintain` can answer correctly without deleting anything, see the `FAILING CONTROL`. A copied database folder can have the same database ID. So a proof never counts as a maintenance run, and the first full run after the opt-in and all tests of withdrawal, physical expiry and restore stay required.

## Order
An opt-in needs two phases, each with its own challenge: **off** before the policy is turned on, **on** before the grant.

1. `enable` notes its own clock. Then it reads the database's time and ID and the policy, calculates the binding, and has the service **issue** a challenge.
2. `maintain` does its ordinary expiry first, and asks nobody for that. Only if the record says `prepared`, it **fetches** the challenge, which is handed out once.
3. `maintain` then begins a separate sweep. It reads the ID and the policy itself, before and after, and **proves** with the binding that it calculated. Nobody tells it the expected one.
4. `enable` asks once a second. `pending` uses nothing up. The first `consumed` uses the challenge up.
5. After phase off, `enable` turns the policy on. After phase on, it publishes the grant.

`enable` in the file lists each step and what a failure there means. There is no retry, and no way around the exchange.

## Questions and answers
Same connection, certificates, exact comparison and end of stream as in `wire-v2.json`. A refusal is an end without a byte. `A` is the attempt, 32 hex digits. All other values are 64. Only lower case.

| Role | Question | Answer |
|---|---|---|
| `enable` | `5tuple-issue 2 A off\|on PREPARATION BINDING` | `5tuple-issued 2 A CHALLENGE` |
| `maintain` | `5tuple-fetch 2 A PREPARATION` | `5tuple-fetched 2 A off\|on CHALLENGE` |
| `maintain` | `5tuple-prove 2 A CHALLENGE BINDING` | `5tuple-proved 2 A CHALLENGE` |
| `enable` | `5tuple-consume 2 A CHALLENGE` | `5tuple-consumed 2 A CHALLENGE` or `5tuple-pending 2 A CHALLENGE` |

- **Here, A is new for every question,** as before. It only ties the answer to its question. PREPARATION names the opt-in.
- **Sizes:** the longest question has 182 bytes and the longest answer 119. Limits: 256 and 128. The older questions keep their limit of 128.
- **No new place:** `enable` and `maintain` use the one that each already has. 16 in all. Nobody keeps a connection open while waiting, and nothing is queued.

**What is hashed,** each SHA-256 over one line with its line ending:

```
5tuple-database 1 <serverUUID(), lower case>
5tuple-binding 1 <hash of the database> <PREPARATION> off <newest revision> <number of policy rows>
5tuple-binding 1 <hash of the database> <PREPARATION> on <revision> <start in ms> <raw hours> <hourly days> <daily days>
5tuple-challenge 1 <lifetime> <serial number> off|on <PREPARATION> <BINDING>
```

`lifetime` is 128 random bits that the service makes at its start, and keeps in memory only. Nothing of this is logged or written anywhere.

## Limits
- **30 s** from the issue of a challenge to everything that depends on it: fetch, proof, consumption, and the service itself seeing the grant in **both** folders. Exactly 30 s is too late. Nothing renews it.
- **150 s** in all for one attempt, both phases and every new challenge included. The service counts from its first challenge, `enable` from just before it.
- **The clock** of the service, of `enable` and of `maintain` is `CLOCK_BOOTTIME`, which goes on while the host sleeps. If it cannot be read, the answer is a refusal.
- **1 s** for one question, as before.

**Commits:**
- **Policy on:** the statement gets one more condition: the database's time is not before the one that was read in step 1, and less than 30 s after it. **The database takes the time when the statement starts,** so a slow one can still write its row later. `enable` checks its own clock afterwards and then stops with `not confirmed`. Nothing is permitted, because phase on is missing.
- **Grant:** `enable` checks the time before each rename. It cannot prevent a pause right before one, so the service decides: if it sees the grant too late, that grant is closed for good.

## States in the service
One challenge at most, in memory. `rules` in the file names every rule.

| From | To | When |
|---|---|---|
| none, or any | issued | `issue` for the preparation that the service follows, both folders hold it, and there is time left. Phase on also needs phase off consumed. After phase on began, there is no phase off any more |
| issued | fetched | the first `fetch` |
| fetched | proved | `prove` with the right binding |
| fetched | ended | `prove` with any other binding |
| proved | consumed | `consume`. In phase on, this gives the permission to go from `prepared` to `enabled` |
| any | ended | 30 s or 150 s are over, a newer challenge, a withdrawal, a changed folder, or the end of the service |

**A newer challenge or a withdrawal also takes back the permission.** Once the grant is active, no age matters any more.

## When something goes wrong

| What | Result |
|---|---|
| The reply to the fetch or the proof is lost, or `maintain` restarts | That challenge is lost. `enable` may issue a new one, which needs a new sweep, within the same 150 s |
| The reply to `consume` is lost | It is used up. `enable` must not commit. It may begin that phase again, within the same 150 s |
| `enable` ends for any reason | It never resumes. `disable` first |
| The service restarts | Everything is gone, and the new one never follows this attempt. `disable` first. Whether that can then confirm the drain is as in `service-v2.json` |
| Database clock set back | A held back "policy on" can still get through. Nothing is permitted without phase on |

**What `maintain` may prove** is in `sweep`: only a complete sweep that began after the fetch, with the same record and policy before and after. Otherwise it stays silent. A sweep for a proof writes nothing to the `maintenance` table.

**Expiry and deletion never need this exchange,** see `independence`. A sweep ends after 30 s at the latest, and a question after 1 s.

## Cleanup
- **The service** forgets challenge and permission at the next look after a withdrawal, and everything when it ends. Nothing is left on disk.
- **`disable`** works as before and needs nothing of this.
- **Tests** make their keys in memory or `/dev/shm`, as in the older contract, and check that none are left. Databases, volumes and folders are new for every test, and deleted afterwards.

## Proposed files, after the review
All in `services/writer/`, in later commits on this branch, without new privileges, roles, settings, mounts or packages:

| File | Change |
|---|---|
| `proof.go` | New: hashes, questions, and the part of `maintain` |
| `proof_linux.go` | New: states in the service, and the clock |
| `proof_linux_test.go` | New: every case, real connections, and a real database |
| `grant.go`, `grant_linux.go` | Four questions, and one condition from `prepared` to `enabled` |
| `grant_commands.go`, `policy.go` | Steps 4a, 5a and the checks of time |
| `maintain.go`, `main.go` | Looks at the local record every second between runs, and the sweep for a proof |
| `grant_other.go` | Only if it needs the same names to compile |
| `README.md` | The new order, and the limitation above |

Tests that opt in today need a `maintain` that runs. `service-v2.json` stays as it is, its test then proves both phases before each live grant.

## Tested with these files
- **A reference program** agrees with every frame, hash and scenario. Every control fails at the step that is named, counted from 0.
- **A separate throwaway version in Go,** put into the service of `f4cb73a`, agrees with all of them too, and with every case of `service-v2.json`.
- **ClickHouse 25.8.33.6:** both existing accounts can already read the ID and the time. The condition in "policy on" refuses at 30 s, and a statement that started at 28.5 s and ran for 3 s was written.

**Not tested:** `enable_cases`, `sweep`, `independence` and `after_opt_in` are requirements only. Neither are the new questions over TLS, a host that really sleeps, and two processes. Nothing was tested in a combined stack.
