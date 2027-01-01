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

Exit code 1 means that a check failed. 2 means that only known gaps were seen, and 0 neither.

## Known gaps

The checks print `GAP` for these and never count them as passed. If one is closed, its check fails until someone turns it into a normal one.

| What happens | What an operator can do until then |
|---|---|
| `disable` fails while the database is away. It says so, but details are readable again when the database returns | Run `disable` again once the database is back, and check that it works. Keep the API stopped until then |
| If an older accounts file is put back while the API runs, a deleted admin's old session works again | Stop the API first. Never back up this file |
| The older file also lets that admin sign in with the old password | Check the list of accounts before others may connect |
| A restored summary history shows windows past the configured retention if the API starts without the history service | Start the restored stack as documented, with plain `up` |
| A backup from before a shorter retention brings back what was deleted since, if it is restored with a longer one | Restore with the shortest retention used since the backup, or delete older backups when you shorten it |
| After `enable` with another `FLOWWATCH_RAW_HOURS`, the status still reports the old value | Recreate the API as well: `docker compose up -d` |

## Not covered

- The general role matrix, browsers, and alerts. Others in #44 check those.
- Backup, restore and migration of the database, and encrypted backups: #45.
- Expiry of hourly and daily totals, sessions that end by time, a wrong clock, a full disk, and a host restart.
- Deletion from disk blocks or snapshots. The checks read files, not the disk below them.
- Age of logs. The stack limits them by size only, while the [privacy rules](../../../docs/architecture/privacy.md) allow 7 days. Nothing here or in the stack deletes them by age.
