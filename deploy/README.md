# Private live stack

Runs the 5Tuple live pages on your own Linux host with Docker Compose: collector, summary history, sign-in and read API, and a web proxy. Everything is built from this checkout.

There are two profiles, and the second is an explicit choice:

| Profile | Files | Keeps |
|---|---|---|
| Summary (default) | `compose.yaml` | Totals per time window. No addresses, ports or protocols. |
| Detail (opt-in) | `compose.yaml` and `compose.detail.yaml` | Also single flow records in ClickHouse, for 2 to 24 hours. These are **activity records**. Hourly and daily totals in ClickHouse, for up to 30 days, only after you [verify the gateway](#keep-hourly-and-daily-totals). |

The pilot in the root `docker-compose.yml` does not change and does not need this directory. Both use UDP 2055, so stop one before you start the other.

**This was tested with synthetic traffic on one host only.** [Limits](#limits) lists what nobody has tried yet.

## What runs

```
gateway --UDP 2055--> collector + relay --pipe--> history --file--> api <--TLS-- proxy <--HTTPS-- browser
                          |                                          |
                 (detail) +--private socket--> writer --TLS--> clickhouse
```

- The proxy has the only published port, on one private or loopback address. The collector uses the host's network, as in the pilot, because it must see the gateway's real address.
- `history` has no network. The API, ClickHouse and the writer are on internal networks without a way out. The proxy and history cannot reach the database. No database port is published, so other machines cannot reach it either, unless the host forwards to it.
- Every container runs without root, capabilities, a writable image or a mount from the checkout, and has limits for memory, CPU, processes and logs. Base images are pinned by digest.
- Of the services on internal networks, only the proxy also has a normal one, because Docker needs it to publish a port. So the proxy is the one that could reach the internet.
- The API accepts connections only from the proxy's fixed address, and the proxy replaces any client address that a browser sends.
- **The host is trusted.** Docker's internal networks do not shut out the host itself. Every process on the host, and the collector because it uses the host's network, can open a connection to ClickHouse and to the API. What stops them there is the login: ClickHouse needs a password that the collector does not have, and the API refuses every address except the proxy's. Do not run untrusted programs or containers with `network_mode: host` on this machine.
- `preflight` checks the settings first. If one is missing or unsafe, nothing starts. On a stack that already runs, [check before you change a setting](#change-a-setting).

## Start the summary profile

You need Linux, Docker Engine 25 and Compose 2.24 or later (tested with 29 and 5.8 only), `openssl`, and root for the secrets.

1. Copy `deploy/.env.example` to `deploy/.env` and fill it in. The file explains each value. It holds no secrets, but it does hold your addresses, so Git ignores it.
2. Make the certificates, outside the checkout. Use the name or address that people will open, without the port:

   ```bash
   sudo deploy/secrets.sh summary /srv/5tuple-secrets flow.home.example
   ```

3. Build and start:

   ```bash
   cd deploy
   docker compose build
   docker compose up -d --wait
   ```

4. Create the first administrator. Docker asks for the password:

   ```bash
   docker compose run --rm accounts bootstrap -file /var/lib/accounts/accounts.json -name admin
   ```

5. Install `ui_ca` from the secrets directory as a trusted authority on the devices that will open the page, then open `FLOWWATCH_ORIGIN`. To use a certificate of your own, replace `ui_cert` and `ui_key` and keep their owner (65530) and mode (0400).

Point the gateway's IPFIX export at the host, as [described for the pilot](../README.md). Add a firewall rule so that only the gateway can reach UDP 2055. Docker publishes the web port past many host firewalls, so choose the bind address with care.

Startup order: `preflight`, `history`, then `collector` and `api`, then `proxy`. The API answers only the proxy, so the proxy's health check covers both: it expects 401, which means "running, and you are not signed in".

## Turn details on

Read [the storage rules](../storage/clickhouse/README.md) first. Three separate steps are needed, and each alone stores nothing:

1. Make the database secrets, and set the five detail values in `.env`, including both switches:

   ```bash
   sudo deploy/secrets.sh detail /srv/5tuple-secrets
   ```

2. Add the second file. From here on, give both files in every command, or set `COMPOSE_FILE`:

   ```bash
   export COMPOSE_FILE=compose.yaml:compose.detail.yaml
   docker compose build
   docker compose up -d --wait maintain
   docker compose up -d
   ```

   The writer now exits and restarts, because storage is still off. That is expected, and `up` without `--wait` is deliberate.

3. Turn storage on:

   ```bash
   docker compose run --rm enable
   ```

   It refuses if `preflight` does, and also by itself unless both switches are `on`.

   The writer listens at its next start after the next maintenance run, and the collector connects by itself. That can take over a minute, because Docker waits longer after each refused start. `docker compose ps writer` shows `healthy` once it listens. New records appear on the page after 10 to 20 seconds, when maintenance has checked them.

### Keep hourly and daily totals

ClickHouse stores no totals until you say that the exporter is a **shared gateway for a whole site**. These totals outlive the flow records. If the exporter served one person, they would describe that person for weeks. Nothing in the traffic can prove what it is, no program here checks it, and neither `enable` nor a start ever does this for you. **If it is one person's device, or you are not sure, leave it unverified.** Everything else works without it.

```bash
docker compose run --rm verify-gateway
```

This is for the exporter in `FLOWWATCH_SOURCE`, and needs both switches. Totals appear after the next maintenance run. They start with the flow records that are still stored, so the first day can be incomplete. No page shows them yet.

To take it back, whatever the switches say:

```bash
docker compose run --rm unverify-gateway
```

The totals are hidden at once, and maintenance deletes them. Flow records stay until they expire. Do this before you change `FLOWWATCH_SOURCE`, because the old alias stays verified otherwise.

These totals are not the summaries: those come from the collector, are in `history`, and do not change with any of this.

## Turn details off

**Delete first, then remove the file.** Leaving out `compose.detail.yaml` stops the programs but deletes nothing. **Setting a switch to `off` is not an opt-out either:** it deletes nothing, and the next `up` stops the collector and the API too. `disable` works whatever the switches say.

```bash
docker compose run --rm disable
```

This blocks reads and deletes stored records and totals, but **keeps the verification**: after another `enable`, totals are stored again. Run `unverify-gateway` as well if you do not want that; the writer stops listening within seconds. Summaries go on. ClickHouse removes the files behind deleted records a little later, so leave `clickhouse` and `maintain` running for a few minutes. This prints `"purged":true` when nothing is stored any more:

```bash
docker compose run --rm maintain maintain -once
```

Then remove the second file, its containers and its volume:

```bash
unset COMPOSE_FILE
docker compose up -d --wait --remove-orphans
docker volume rm flowwatch-private_events flowwatch-private_detail-record flowwatch-private_flow-socket
```

Without `--remove-orphans` the detail containers keep running. Without the last line an empty database, the record of the withdrawal and an unused volume for the socket stay.

### If `disable` fails

Read the report that it prints. **Write down `requested_at` of your first attempt:** everything must be deleted within 24 hours of it, or earlier if the normal limit of a record ends earlier. Trying again does not restart that time.

- **`"blocked_by"` is `detail record`**, for example while the database is away: details are blocked, also after any restart. Repair the cause and repeat `disable` until it exits with 0. `maintain` deletes by itself once the database is back.
- **`"blocked_by"` is `database`**: only this database blocks. Repair the directory of the [detail record](../storage/clickhouse/README.md#the-detail-record) and repeat `disable`.
- **`"blocked_by"` is `NOTHING`**, and the error says `DETAIL IS NOT BLOCKED`: neither of them could be changed, for example on a read-only disk. **The old permission still holds, and no program can block details by itself.** Someone with access to Docker on this host must do the following now. Without a report, for example because the container could not start, do the same.

This is an emergency measure, not a withdrawal. Until step 2 is done, a return of the database, a restart of Docker or a reboot can make old details readable again and store new ones. So repair and restart nothing before.

1. Stop storing and reading details:

   ```bash
   docker compose stop writer api
   ```

2. Start the API again without details, with the first file only. Summaries are back after a few seconds:

   ```bash
   docker compose -f compose.yaml up -d --no-deps api
   ```

3. Check both. The first command must not list `writer`. The second must not name a network that ends in `_store`:

   ```bash
   docker compose ps --services --status running
   ```

   ```bash
   docker inspect -f '{{range $name, $_ := .NetworkSettings.Networks}}{{println $name}}{{end}}' "$(docker compose ps -q api)"
   ```

   Also sign in: summaries must move and details must be refused.
4. **Do not run `up`, `start` or `restart` with both files for `writer`, `api` or the whole stack before step 6.** That brings the old permission back.
5. Repair the disk and start only the database. Then repeat this, with the time that you wrote down, until it exits with 0 and reports `"deletion_confirmed":true`:

   ```bash
   docker compose start clickhouse
   ```

   ```bash
   docker compose run --rm disable -requested-at YYYY-MM-DDTHH:MM:SSZ
   ```

6. Let maintenance confirm that nothing is stored. It must print `"purged":true`:

   ```bash
   docker compose run --rm maintain maintain -once
   ```

Only now use both files again, or go back to summaries as above. Details stay refused until someone runs `enable`.

**The deadline.** Before step 5, `maintain` knows nothing of the withdrawal and deletes only what expires anyway. So the 24 hours can be missed. `deadline` in the last report covers only the 24 hours, not records whose own limit ended earlier. Look at it, and compare your note with the time of step 6. If it says `missed` or `unproven`, if more than 24 hours lie between them, or if nobody knows the first time, **report the deadline as missed or not verified, never as met.** Without the first time, leave out `-requested-at`. An empty store now does not prove that it was emptied in time.

Keep only the times, the reported status and the result of the checks in your private incident notes, never the record, accounts, addresses or traffic.

Nobody can tell whether data without a valid record was withdrawn. So `enable` refuses it and deletes nothing. This includes every detail store from before the record existed. Do not remove or edit the record to get around that, and never restore it from a backup. Only an explicit `disable` deletes.

The tests for all this are separate from those [below](#tests), and need the same:

```bash
sudo python3 deploy/tests/withdrawal.py
```

They use the images of `FLOWWATCH_TAG`, `127.0.20.1` to `127.0.34.1`, and take about four minutes. Each case has a fixed number of checks. An observation of the database that fails counts as a failure, never as "nothing stored".

Controls show that the checks can fail. `--old-api IMAGE` adds an API from before the record. `outage --plant FAULT` plants one fault: `grant` puts the old permission back, `write` adds a row after the deletion, `missing` takes the database away during the observations, and `unstable` keeps the number of rows changing. It exits with 1 if exactly that fault was caught, and with 2 if not. They do not cover a real full disk, a power loss or a reboot.

## Look after it

- **Status.** `docker compose ps`. Window totals, gaps and freshness:

  ```bash
  docker compose exec history /flowwatch-history report -db /var/lib/flowwatch/history.db -source YOUR_SOURCE_ALIAS
  ```

  Sink counters without any addresses are in `docker compose logs collector writer maintain`. To count stored details, sign in as an administrator and use the overview.
- **Ready.** `up --wait` fails if the collector cannot get UDP 2055 or keeps restarting. Healthy containers are still no proof that data arrives. Sign in and check that totals move.

  If something else on the host was using UDP 2055, find out what it is and resolve that safely first. Then, with the same project and files as before:

  ```bash
  docker compose stop collector && docker compose up -d --wait
  ```

  Without the `stop`, `up --wait` can fail again at once, because Docker waits longer and longer between restarts. With details on and storage not enabled, leave out `--wait`, because the writer is not healthy then. If the collector still does not become healthy, read `docker compose logs collector`.
- **Stop and start.** `docker compose down` keeps the volumes. Summaries, accounts and details are there after `up`. Everyone must sign in again after an API restart.
- **Update.** Build again, then start as [below](#change-a-setting). Set `FLOWWATCH_TAG` to build and run under another tag, so that going back is a change of one value. Stored formats may not go back; make a backup first.
- **Logs.** Each container keeps at most 3 files of 5 MB. The proxy writes no access or error log, because both would hold client addresses.
- **Certificates** last 397 days. Nothing renews them. `secrets.sh` explains how to replace them.
- **Remove everything**, including accounts and stored data: `docker compose --profile tools down -v --remove-orphans`, with both files if you used both. Then delete the secrets directory.

### Change a setting

Compose replaces containers before `preflight` has looked at the new settings. A refused value then leaves the replaced ones stopped, also the summary services. So check first, and go on only if that works:

```bash
docker compose run --rm preflight && docker compose up -d --wait
```

With details and storage not enabled, leave out `--wait`, because the writer is not healthy then. If you did run `up` with a bad value, correct it and run the line above: that starts what was stopped. Until then the relay keeps at most 64 windows for 10 minutes.

### Back up and restore summaries

Back up the `history` volume only. **Never copy or snapshot the `events` volume:** a copy brings back records that were deleted or had expired. Backed-up summaries do not expire inside the archive, so delete archives yourself when their retention is over.

The volume belongs to user 65531, group 65532. The directory has mode 0700, `history.db` 0600. Stop what uses it, copy, and start again. While the collector is stopped, its traffic is not counted and appears as a gap.

```bash
docker compose stop collector history api
```

```bash
docker run --rm -i --network none --user 65531:65532 --entrypoint tar -v flowwatch-private_history:/from:ro flowwatch-private/preflight:local -c -C /from . > summaries.tar
```

```bash
docker compose up -d --wait
```

To restore into a separate, empty stack, give it its own `.env` with other addresses but the same `FLOWWATCH_SOURCE`, another project name (`-p`) and its own secrets. It starts without accounts and without details:

```bash
docker compose -p restored --env-file restored.env create
```

```bash
docker run --rm -i --network none --user 65531:65532 --entrypoint tar -v restored_history:/to flowwatch-private/preflight:local -x -C /to < summaries.tar
```

```bash
docker compose -p restored --env-file restored.env up -d --wait
```

Windows that are past their retention are deleted as soon as the restored history starts.

### Settings that are not secret

All of `.env` except that it names private addresses. Secrets exist only as files in the secrets directory: each has one service as its owner, and Compose mounts it into the services that need it. ClickHouse itself gets only password hashes. No password is in an environment variable.

## The relay

The collector writes one line per window to its output and waits if nobody reads it. If the history froze, the collector would soon stop receiving. `relay/` is a small program in the collector's container that always reads that output and passes it on through a named pipe.

It holds at most 64 windows and 256 KiB, in memory only. The oldest window goes first. A window also goes 10 minutes after it ended, even if nothing new arrives, and a line over 64 KiB or without a valid end is refused. At most one window is in the pipe, so an old one cannot wait there unnoticed. The history shows lost windows as a gap, never as zeros.

When the collector ends, for any reason, the relay ends with the same exit code and Compose restarts both. On a stop the collector gets 1.8 seconds and everything ends within 2, also with a frozen history.

Its counters are in the collector's log: at exit, hourly, and at most once a minute while windows are being lost. `received` always equals `delivered` plus `held` plus everything `dropped_`. They count windows, and are separate from the receive losses that the collector reports. `delivered` means the history has read the window, not that it is stored.

## Tests

```bash
cd deploy/relay && go vet ./... && go test -race ./...
```

```bash
sudo python3 deploy/tests/run.py --build
```

The second runs seven scenarios side by side, in about two and a half minutes, each in its own project with its own volumes, on loopback, with made-up traffic and throwaway secrets. It uses UDP 2055 on `127.0.1.1` to `127.0.11.1`, TCP 18441 to 18451 on `127.0.0.1`, and networks between `172.31.27.0` and `172.31.37.7`. Name scenarios to run only those. It needs root, Docker with Compose, Python 3.11, `openssl`, `curl` and `pgrep`, and was measured with 4 CPUs: about 1.3 GB of memory at the peak, and about 1.3 GB of images besides the build cache. It exits with 1 if any check fails, and lists what it did not run. `FLOWWATCH_TAG` chooses the images. `--browser` adds a journey in Chromium to `summary` and `detail` and needs Node with Playwright. Chromium drops its requests when a Docker network comes or goes on the same machine, so the two journeys wait until the other scenarios have ended and then run one after the other. All of it then takes about six minutes. The journey signs in and out, and then leaves several tabs alone while the session ends. Each must clear itself, also if an answer arrives late, and show nothing private after Back and Forward. For the latest case the test itself keeps a page from cancelling its request and from reloading.

- `settings`: the rules above hold in both models, unsafe and missing settings are refused, and a start that cannot work is not reported as a success.
- `summary`: fresh start, isolation of the running containers, sign-in, exact totals, a frozen history, restarts, backup and restore, no traces of details.
- `detail`: nothing stored before it is enabled, exact records, roles, database away, disable, enable again, rollback.
- `gateway`: no stored totals until the gateway is verified, exact ones afterwards, and removal.
- `writer`: the writer is frozen for 20 seconds, and killed under load.
- `overflow`, `overflow-detail`: the history is frozen for over 70 seconds.

## Limits

- Not tried: a real gateway, a second machine on the LAN, more than one exporter, load, a full disk, a host reboot, IPv6, rootless Docker, SELinux, AppArmor, browsers other than Chromium, and retention over real hours or days.
- A collector restart loses what arrives meanwhile. A crash also loses the window that was being counted.
- If the writer or the database is away, details of that time may be lost while summaries stay complete.
- Anyone who controls Docker on the host can read everything.
