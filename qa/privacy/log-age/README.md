# Age of logs

For [#174](https://github.com/StealthCat/5tuple/issues/174). `check.py` is the read-only check of [the operator's guide](../../../docs/operations/log-retention.md). It proves the age of a log by the age of its container, because Docker deletes both together. A passing check covers Docker's own logs only. It never clears the pilot.

## Tests without Docker

```bash
python3 -m unittest discover qa/privacy/log-age
```

They need Python 3.11, and use made-up answers and a controlled clock: a quiet service over 30 days, a missed maintenance window, every hour of a daily check, answers of Docker that do not match its list, a restart, rotation, stopped, one-off and left-over containers, a removal that Docker could not finish, other log drivers, contradicting clocks, an engine that fails or is silent, and private text in labels, states and errors that must not be printed.

## Lab

```bash
sudo python3 qa/privacy/log-age/lab.py
```

**Use an empty, disposable Docker engine.** It refuses one that holds any container. It needs the programs of [`deploy/tests/run.py`](../../../deploy/tests/run.py) and the images of the stack; `FLOWWATCH_TAG` chooses them. All three scenarios take about two and a half minutes, one after the other. Name some to run only those.

| Scenario | What it shows |
|---|---|
| `fixtures` | Every start writes a new random marker. After a replacement no marker of the previous containers is left, for a quiet service and for one whose log has rotated. Before that: `restart` and plain `up` keep them. Removal fails once, a service is missing from the file, a one-off container stays, a log is forwarded, and the engine is away. Each is reported |
| `summary`, `detail` | The real stack under made-up traffic, replaced twice: previous containers and the account's ID are gone from all logs, volumes, accounts and totals stay, and how long people and the collector are cut off. `detail` also looks for log tables and log files in the running database |

- Removal fails because a helper between Compose and Docker answers that one request with an error. Docker's own files are never opened.
- It removes only its own containers and networks, by ID. It leaves its volumes, and prints how many.
- Aged containers are simulated with a limit of a few seconds, or with a controlled clock. Nobody waited 7 days.
- CI does not run any of this.
