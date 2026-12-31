# Unattended cleanup

An example for Linux with systemd. It deletes old history on time even when `ingest` is not running. Nothing here is installed or started for you, and it needs no root access.

| Unit | Does |
| --- | --- |
| `flowwatch-history-cleanup` | Every 15 minutes, deletes data that expires within 6 hours. Stops after 5 minutes if it hangs. |
| `flowwatch-history-check` | Every hour, fails if any data has less than 3 hours left. This also notices a cleanup that never runs. |
| `flowwatch-history-alert@` | Runs when either one fails. It writes to the system log until you change it. |

Data stays usable for 6 hours less than the retention. In exchange, a cleanup can fail for almost 6 hours before anything outlives its deadline, and you hear about it from the first failure. The lead can be at most half the retention. If you change it, keep the margin at least one hour below it.

## Set it up

The units expect the program and the history in `~/flowwatch`, and must run as the owner of the history file. Edit the paths if yours differ. Then, from this directory:

```sh
mkdir -p ~/.config/systemd/user
cp flowwatch-history-*.service flowwatch-history-*.timer ~/.config/systemd/user/
systemctl --user daemon-reload
systemctl --user enable --now flowwatch-history-cleanup.timer flowwatch-history-check.timer
loginctl enable-linger
```

The last command keeps the timers running while you are signed out.

Test both paths before you rely on it. The first command should succeed. The second should show an alert:

```sh
systemctl --user start flowwatch-history-cleanup.service
systemctl --user start flowwatch-history-alert@test.service && journalctl -t flowwatch-history -n 1
```

Another scheduler works too. Run the two commands from the `ExecStart` lines at the same intervals and report any exit code other than 0.

## When it fails

`cleanup failed` is an error in that run. `cleanup is behind` means less than 3 hours are left. `retention exceeded` means data is in the file that should be gone. Reads hide expired data in every case.

If the cleanup is behind and you cannot fix it at once, turn off access:

1. Stop `ingest` and everything that reads the history.
2. Block the file: `chmod 000 ~/flowwatch/history.db*`
3. Fix the cause. A full disk, a lock held by another program and a wrong clock are the likely ones.
4. Restore access for the cleanup only: `chmod 600 ~/flowwatch/history.db*`
5. Run the `expire` and `check` commands. When both succeed, start the rest again.

If you cannot fix it before the deadline, delete the history as described under [withdrawal](../../README.md#withdraw).

A computer that is off or asleep deletes nothing. The cleanup runs when it starts again. If it may be off for longer than the lead, delete the history first.

## Remove it

```sh
systemctl --user disable --now flowwatch-history-cleanup.timer flowwatch-history-check.timer
rm ~/.config/systemd/user/flowwatch-history-*
systemctl --user daemon-reload
```
