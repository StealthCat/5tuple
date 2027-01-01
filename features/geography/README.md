# Country and ASN exploration

Open the [standalone preview](../../dashboard/features/geography/preview.html) locally. It uses a fixed synthetic snapshot dated 2026-12-01 and original schematic outlines. No installation, credentials or network requests are needed for the preview. [Desktop](../../dashboard/features/geography/screenshots/1440.png) and [phone](../../dashboard/features/geography/screenshots/390.png) captures show the same snapshot.

Select one endpoint side per record. IP family, country and network filters intersect across the map, both tables and coverage counts. Rank by records or reported byte deltas. Missing byte reports stay unknown and sampling is never scaled. Country and ASN groupings can overlap, so do not add their totals. Private, reserved, malformed and unmatched endpoints have separate coverage actions. ASN coverage can remain available without a country match.

Use Tab and Enter or Space on a marker or table entry, then Tab to **View matching flows**. The first marker wins when two would overlap. Countries without marker space or a representative point stay in the table. If the local illustration fails, the tables and controls remain independent. The preview resolves synthetic IDs only. Geography is registration context, never proof of physical location.

## Boundaries

- Use the [trusted local adapter](../../integrations/geo/README.md) outside the served tree. The fixture generates fictitious prefix associations from numbers shaped like public IPs to exercise the same reserved-range exclusions. No site data, actual allocation claims or restricted datasets are included.
- `snapshot(provider, {flows, range, partial})` expects at most 5,000 distinct, already authorized and time-filtered v1 records. Only `summary` is suitable for the authorized detail client. It carries version and date information, counts and random cell references. Keep the resolver and membership index with the trusted caller. An opaque reference grants no permission. Recheck authorization and snapshot ownership before resolving and releasing records. Call `clear()` on departure, expiry, withdrawal or sign-out.
- The dashboard uses `GeoExplorer.create(host, {pivot})`, `draw(summary)` and `leave()`. The callback receives the filtered references for the selected group. Only the synthetic harness substitutes generated sample IDs. A live route would need an authorized server-side resolver. The current Flows API cannot express these exact sets by ID. Do not silently widen a pivot to an address range.
- Shared route and runner changes follow #34 per #1. The dashboard runner entry will use `{ name: 'geography', dir: 'features/geography', unit: 'model.test.js', capture: 'flag' }`. Trusted-side suites run separately from the dashboard.

## Verification from repository root

Use Node and the dashboard's Playwright and Chromium installation.

```sh
node --test integrations/geo/local.test.js features/geography/snapshot.test.js dashboard/features/geography/tests/model.test.js
node --require ./dashboard/tests/offline.js dashboard/features/geography/tests/browser.js
```

Regenerate the synthetic summary with `node features/geography/generate.js`. The snapshot test checks parity. Append `--update` to the browser command to replace the screenshots. No real licensed database, live authorization path, deployment or external service was exercised.
