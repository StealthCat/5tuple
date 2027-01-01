# Delete logs within 7 days

The [privacy rules](../architecture/privacy.md) allow operational logs and audit events for at most 7 days. Docker limits them by size only (3 files of 5 MB per container). A quiet service never reaches that, so its first entry would stay for as long as its container.

**Docker deletes a log together with its container.** So the containers must be replaced in time, and someone must check that it worked. Restarting is not enough: `restart`, `stop` and a plain `up -d` keep the container and its log.

## What is kept where

| What | Where | Who deletes it |
|---|---|---|
| Audit events for sign-in, accounts and alerts | log of the `api` container | this procedure |
| Output of every other service, also those that ran once | log of each container | this procedure |
| Pilot output with its summary windows | log of the pilot's container | this procedure |
| Proxy access and error log | not written | - |
| ClickHouse server log | fatal messages in the container's log, no log files | this procedure |
| ClickHouse log tables | switched off, and none found in the lab | - |
| Logs forwarded elsewhere, the host's journal, snapshots or backups of Docker's data, output that someone saved | your host | **you** |

## Before real traffic

**The pilot stays blocked** until a person has confirmed all of this, with name and date. No program can do it, and the lab results below do not replace it.

- [ ] The check below says `Docker's logs: VERIFIED` on this host.
- [ ] The short outage and the sign-outs are accepted, and the maintenance window is approved.
- [ ] Someone is responsible for the daily check and for acting on it within 48 hours.
- [ ] Container logs are not forwarded, or the other place deletes them within the same 7 days.
- [ ] Docker's data directory is in no backup or snapshot, because a copy would bring deleted entries back.
- [ ] Output that someone saved is deleted in time too.

If one of these cannot be shown, or a deadline is missed, stop the collector and the proxy until it is solved.

## Check, every day

```bash
python3 qa/privacy/log-age/check.py
```

It asks Docker for dates only. It changes nothing, and never reads or prints log text. Add `--project NAME` for every project if there are several, such as a restored stack or the pilot.

| Exit code | Meaning | What to do |
|---|---|---|
| 0 | Every container of the project is younger than 5 days | Nothing |
| 1 | A log is overdue, or will be within 48 hours, or a replaced container is still there | Replace the containers now, or stop them and find out why |
| 2 | **Not verified.** Docker did not answer, a log goes elsewhere, the clock is wrong, a project is missing or unknown | The same as overdue, until you have found the reason |

## Replace the containers, at most 5 days apart

This is an optional maintenance step for a person to run in an approved window. Nothing here starts it by itself. With Monday and Thursday as an example, one missed day is still noticed 48 hours before the limit.

Look into open incidents first: **all earlier log entries are deleted, also recent ones.** Run everything in `deploy/` with the same files, project name and profiles as always. With details, set `COMPOSE_FILE` as in the [stack guide](../../deploy/README.md).

1. Look at all containers, also stopped ones, and write down their IDs:

   ```bash
   docker ps --all
   ```

   ```bash
   python3 ../qa/privacy/log-age/check.py --list > previous-containers
   ```

2. Replace them. Leave out `--wait` if details are on but storage is not enabled:

   ```bash
   docker compose run --rm preflight && docker compose up -d --force-recreate --wait
   ```

3. Check that every previous container is gone, under any name:

   ```bash
   python3 ../qa/privacy/log-age/check.py --gone previous-containers
   ```

   Then delete that list.

**If a container is left,** Compose could not remove it, or the files you named do not contain that service, such as one from the detail profile or a one-off `run`. Find out what it is before you remove it by its ID with `docker rm ID`. Do not use `--remove-orphans` for this: it also removes services that only another file names. Do not add `-v`, and do not use `down -v`. The volumes hold summaries, accounts and details.

### What it costs

Measured on one disposable machine with made-up traffic and one-second windows, at least twice per profile. Your host will differ.

| | Summary | Detail |
|---|---|---|
| Time for the command | 8 s | 14 to 16 s |
| Page not available | 2 to 3 s | 4 to 8 s |
| Gap in the collected traffic | 5 s | 6 to 9 s |
| New details visible after the command | - | within 10 s |

Everyone had to sign in again. Accounts, earlier summaries and details were still there.

## Limits

- Deleting a file does not overwrite the disk. Old blocks can remain, as with every other deletion here.
- The check trusts Docker's dates and the host's clock. It notices a clock that contradicts them, not one that was always wrong.
- It cannot see the copies that are yours to delete.
- Not tried: a real host, 7 real days, rootless Docker, Docker versions other than 29, and a power failure during the replacement.
