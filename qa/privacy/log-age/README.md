# Age of logs

For [#174](https://github.com/StealthCat/5tuple/issues/174). `check.py` is the read-only check of [the operator's procedure](../../../docs/operations/log-retention.md). It proves the age of a log by the age of its container, because Docker deletes both together.

```bash
python3 -m unittest discover qa/privacy/log-age
```

The tests need Python 3.11 and no Docker. They use made-up answers and a controlled clock: a quiet service over 30 days, a restart, a stopped container, rotation, a removal that Docker could not finish, forwarding drivers, contradicting clocks, an engine that fails or is silent, and private text that must not be printed.
