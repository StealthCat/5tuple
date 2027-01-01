# Delete logs within 7 days

The [privacy rules](../architecture/privacy.md) allow operational logs and audit events for at most 7 days. Docker limits them by size only (3 files of 5 MB per container). A quiet service never reaches that, so its first entry would stay for as long as its container.

**Docker deletes a log together with its container.** So replace the containers in time, and check that it worked. Restarting is not enough: `restart`, `stop` and a plain `up -d` keep the container and its log.

## What is kept where

| What | Where | Who deletes it |
|---|---|---|
| Audit events for sign-in, accounts and alerts | log of the `api` container | this procedure |
| Output of every other service, also those that ran once | log of each container | this procedure |
| Pilot output with its summary windows | log of the pilot's container | this procedure |
| Proxy access and error log | not written | - |
| ClickHouse server log | fatal messages in the container's log, no log files | this procedure |
| ClickHouse log tables | switched off in the server settings | - |
| Logs forwarded elsewhere, the host's journal, snapshots or backups of Docker's data, output that someone saved | your host | **you** |

## Before you start

The stack is **not ready for real traffic** until all of this is true. Write down who is responsible and when it was checked.

- [ ] The check below ends with `VERIFIED`.
- [ ] Both jobs below run on a schedule, and a named person is told when one fails.
- [ ] Nothing forwards container logs to another place, or that place deletes them within the same 7 days.
- [ ] Docker's data directory is in no backup or snapshot. A copy would bring deleted entries back.

## Twice a week: replace the containers

For example on Monday and Thursday, in `deploy/`, with the same files as always:

```bash
docker compose run --rm preflight && docker compose up -d --force-recreate --remove-orphans --wait
```

With details, set `COMPOSE_FILE` as in the [stack guide](../../deploy/README.md), and leave out `--wait` while storage is not enabled.

- Volumes stay, and with them summaries, accounts and details.
- Everyone must sign in again.
- The collector receives nothing until it runs again. That time appears as a gap.
- All earlier log entries are gone, also recent ones. Look into an incident before you run this.

## Every day, and after each replacement: check

```bash
python3 qa/privacy/log-age/check.py
```

It only asks Docker for dates, and never reads or prints log text. Add `--project NAME` for every project if there are several, such as a restored stack or the pilot.

| Exit code | Meaning | What to do |
|---|---|---|
| 0 | Every container is younger than 5 days | Nothing |
| 1 | A log is overdue, or will be within 48 hours | Replace the containers now, then check again |
| 2 | **Not verified.** Docker did not answer, a container could not be removed, a log is forwarded, the clock is wrong, or a project is missing | Treat it like an overdue log until you have found the reason |

If a log is overdue and the containers cannot be replaced, stop the collector and the proxy until it is solved.

## Limits

- Deleting a file does not overwrite the disk. Old blocks can remain, as with every other deletion here.
- The check trusts Docker's dates and the host's clock. It notices a clock that contradicts them, not one that was always wrong.
- It cannot see the copies that are yours to delete.
