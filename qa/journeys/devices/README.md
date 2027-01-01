# Devices against the real services

Checks the Devices page of the live shell with the real `flowwatch-api`, real sign-in and a real ClickHouse. All events are made up, in documentation address ranges. Part of #43.

```
node qa/journeys/devices/run.js            # about 30 seconds after the first build
node qa/journeys/devices/run.js --update   # also writes the screenshots
node qa/journeys/devices/run.js --dashboard DIR   # check another copy of dashboard/, for planted faults
node qa/journeys/devices/controls.js       # shows that failures are noticed and cleaned up. No Docker needed
```

It needs Docker, Go, OpenSSL, Node 22 and Playwright with Chromium. It starts its own database, accounts, certificate and services on free loopback ports, and removes them at the end, also after a failure. It removes only the container whose id it got itself. A failed teardown fails the run and says what is left. If the script itself is killed, remove the container with the label `5tuple-devices` and the folder in the temporary directory whose name starts with `5tuple-devices-`. Don't run it next to other Docker work on the same machine: a full cleanup elsewhere (#160) would remove its database.

Each check runs at 1280 and 390 px. Statuses, messages and private content are separate assertions.

| Part | What is checked |
|---|---|
| Exact range | One fixed range of 37 minutes in the address and in every detail request. Events one millisecond before the start and exactly at the end are left out. Those at the start and one millisecond before the end count |
| Contributors | Records, bytes, packets and peers of every address, and the peers, protocols and directions of one address, equal the list of seeded events in `stack.js`. They are never compared with a database query. Missing bytes are not zero, and sums beyond 64 bits are exact. Every minute of the timeline too: the one minute without any event is unknown, and a minute without this address is zero |
| Navigation | The address and range reach the flow explorer, and Back and Forward return to the same address |
| 504, 503 | The database container is paused, then stopped, then started again |
| 401, 403 | A role is taken away, which ends the session. A viewer signs in, and also asks the service directly |
| Late answer | A real answer with addresses is held while the person signs out in another tab, or loses the role. It arrives on the old page afterwards. The sign-out must restart the page. After a lost role, a 401 and the visible sign-in prompt count as well, because Devices may hear of it first. The session answer is held back until then, so that Devices has to clear itself |
| Withdrawal | A policy row switches detail off while an address is open and the events are still stored. Then the service runs without detail. Back to the entry of the open address is checked after both |

## Known gaps

The last line counts them apart from passed and failed checks. The exit code is 1 if anything failed, 2 if nothing failed but known gaps remain, and 0 only if all is clean. So today a good run ends with 2. Each prints `GAP` with its issue. It turns into a passed check once fixed, and into a failure if it changes into anything else.

| Gap | Issue |
|---|---|
| After the stored policy withdraws detail, the service still says that detail is available | #173 |
| For that reason, a paused page with a valid session keeps the open address and its peers. The page clears them as soon as the status says so | #173 |

Once #173 is fixed, the page will no longer ask for records after the withdrawal. The two steps after it expect those answers, so they need a change then.

## Limits

- The dashboard files are served by the browser test, not by the proxy. The Compose journey in `deploy/tests` covers the proxy.
- The late answer is held in the browser, after the service sent it. The reload of the page is refused, so that the old page is still there. For the lost role, the page's own check is started by an event instead of waiting for it.
- Events are written straight into the events table, and the summary history is made up. The collector and the writer are not part of this.
- Not checked here: names (no identity source is connected), more than 50,000 events, alerts, retention and expiry, recovery, other browsers, screen readers.
