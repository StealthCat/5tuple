# Expiry and losing access during recovery

Checks for [#44](https://github.com/StealthCat/5tuple/issues/44) on the assembled [private stack](../../../deploy/README.md), in both profiles: what people can still read after data expires, and when their access ends while something is away or coming back. All traffic, accounts and markers are made up. Every scenario makes its own containers, volumes and secrets on loopback and removes them.

```bash
sudo python3 qa/privacy/retention/run.py --build
```

It needs the same programs as [`deploy/tests/run.py`](../../../deploy/tests/run.py), and uses its `Stack` and `Checks`. Do not run both at the same time. The five scenarios run side by side in about three minutes. It uses UDP 2055 on `127.0.41.1` to `127.0.47.1`, TCP 18481 to 18487 on `127.0.0.1`, and networks between `172.31.67.0` and `172.31.73.7`. `FLOWWATCH_TAG` chooses the images. Name scenarios to run only those.

| Scenario | What it checks |
|---|---|
| `access-summary`, `access-detail` | An answer is held back by a locked history or a stalled database. Meanwhile the person signs out, or is disabled, demoted, deleted or given a new password. Then: the database away and back, a damaged, missing or replaced accounts file, and a killed API. At the end, made-up input is searched in logs and volumes, with planted copies as a control |
| `summary` | A shorter and then longer summary retention, a replay, and a backup restored into a separate stack |
| `second` | One summary window in the second it expires, while cleanup is stopped |
| `detail` | A shorter and then longer retention of flow records, also after a database restart, while cleanup is stopped. With `--hour` also the end of an hour, when records really expire |

`evidence.py` judges what an answer, a series of answers or a search really shows. Its own tests plant bad evidence next to good evidence. They need no root and no Docker:

```bash
python3 -m unittest discover qa/privacy/retention
```

- **Answers:** every answer is checked against [the contract](../../../contracts/api/openapi.json), at every level. Repeated keys, which most JSON readers hide, are refused. An answer is empty only without rows, totals or a next page.
- **Refusals:** the status and the whole body count. Only the exact, known error is a refusal.
- **Series:** an unexpected answer is a failure of its own, also if a known unsafe result came as well.
- **Expiry:** at least ten answers are needed on each side, and every answer is judged.
- **Searches:** a file or directory that cannot be read stops the search. Only the running database may remove files meanwhile.

**Exit code 1** means that a check failed. **2** means that no check failed, but unsafe results with a ticket are still there. 0 means neither. Code 2 is not a pass.

## Unsafe results that are still open

These are confirmed and block a release. The checks print `DEFECT` for the product and `UNMET` for the recovery procedure, which does not exist yet, each with what was observed and what is required. They are never counted as passed.

Only exactly the observed result counts as the known one. An error, a timeout or any other answer is a failure. The required result also fails, with a message to make it a normal check, so the change that fixes a ticket must do that here.

| Ticket | Observed | Required | What an operator can do until then |
|---|---|---|---|
| [#171](https://github.com/StealthCat/5tuple/issues/171) | `disable` fails while the database is away, and says so. Details are readable when it returns | No details | Stop the API. Run `disable` again once the database is back, and check that it works |
| [#172](https://github.com/StealthCat/5tuple/issues/172) | An older accounts file is put back while the API runs. A deleted admin's session works again | 401 | Never put an older accounts file back |
| [#173](https://github.com/StealthCat/5tuple/issues/173) | The API starts on a restored history without the history service. Windows past the configured retention are readable | Only windows within it, or a refusal | Start the stack as documented, with plain `up` |
| [#173](https://github.com/StealthCat/5tuple/issues/173) | After `enable` with a shorter `FLOWWATCH_RAW_HOURS`, the status reports the old value | The value in force | Recreate the API as well: `docker compose up -d` |
| [#45](https://github.com/StealthCat/5tuple/issues/45) | A backup from before a shorter retention is restored with a longer one. Windows deleted since are readable | Only the others | Do not open a restored stack |
| [#45](https://github.com/StealthCat/5tuple/issues/45) | A deleted admin can sign in with an older accounts file | 401 | Never restore accounts. Start with a new first account |

## Not covered

- The general role matrix, browsers, and alerts. Others in #44 check those.
- Backup, restore and migration of the database, encrypted backups, and replaying withdrawals after a restore: #45.
- Expiry of hourly and daily totals, sessions that end by time, a wrong clock, a full disk, and a host restart.
- Deletion from disk blocks or snapshots. The checks read files, not the disk below them.
- Age of logs: [#174](https://github.com/StealthCat/5tuple/issues/174). The configuration limits them by size only, while the [privacy rules](../../../docs/architecture/privacy.md) allow 7 days. This was read, not tested.
