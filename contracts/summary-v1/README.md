# Summary v1 contract checks

- `schema.json`: JSON Schema (2020-12) for one row. [The format guide](../../docs/summary-v1.md) defines what each field means.
- `cases.json`: valid and invalid rows for any component to test against.

## Run

For a portable check of the cases and documented example, run `go test ./...` inside `contracts/summary-v1`. This module needs a separate CI step. Tests here do not bind any ports. With the offline dashboard checked out, run `node --test dashboard.test.cjs` from this same directory to verify the viewer against the shared fixtures. Use Node 24 for exact integer checks.

You need Go 1.23 or later on Linux or macOS, and UDP port 2055 free on 127.0.0.1. From this directory:

```bash
go run .
```

This takes a few seconds. It checks every case and the example in the format guide. It then builds the collector, sends it synthetic packets over loopback and compares each emitted row with the expected counts.

To check a saved file or another tool's output (`-` reads standard input):

```bash
go run . FILE
```

Any failure exits with status 1. This is a separate Go module, so its schema library never reaches the collector's dependencies or image.

## Using the cases

Each `line` is the exact text of one row. Pass it to your parser as text; decoding it first would hide truncated lines and rounded integers.

| Key | Meaning |
|---|---|
| `valid` | whether the row conforms |
| `reason` | why an invalid row fails |
| `at`, `keyword` | the location and schema rule that must fail, or `json` when the line is not JSON |
| `exceeds_safe_integer` | valid, but holds a count above 2^53 - 1. A browser must read it exactly or report it, never round it. |

## Limits of the schema

Set `format` checking on in your validator. Many ignore it by default and would then accept 30 February.

JSON Schema cannot compare fields, so the command also checks these relationships:

- `ipv4`, `ipv6`, `vlan` and `interfaces` are each at most `records`.
- `sampling` is at most `records + options`.
- `invalid` and `missing_template` are each at most `datagrams - rejected`.

They follow from the field definitions. A row that breaks one points to a producer bug, but consumers may flag it rather than reject it.
