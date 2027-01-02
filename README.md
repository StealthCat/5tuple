# 5Tuple

**See every flow**

5Tuple helps you understand what your gateway reports over IPFIX. Follow the rate of decoded records, spot missing templates and tell a quiet interval from a gap in collection. What you can see depends on the gateway’s export settings, sampling and coverage.

[Quick start](docs/release/quick-start.md) · [Setup guide](docs/release/setup.md) · [Try the demo](#try-the-offline-demo) · [Pilot runbook](docs/pilot.md) · [Roadmap](https://github.com/StealthCat/5tuple/issues/1) · [Release checklist](https://github.com/StealthCat/5tuple/issues/47)

![Desktop viewer showing 9,324 synthetic records, two hatched gaps and a separate stretch of zero activity](docs/images/traffic-overview.png)

*The desktop view uses Navy. The phone shows the same synthetic demo in Oxblood.*

## Try the offline demo

You need Git and a browser. The demo runs from one local file without a build, account, server or gateway.

```sh
git clone --depth 1 https://github.com/StealthCat/5tuple.git
cd 5tuple
```

1. Open `dashboard/index.html` from the checkout in your browser. Choose **Load synthetic demo**.
2. Select **First gap**. The hatched interval spans five minutes with no usable window. Activity during that time is unknown. Choose **Next gap** to inspect the second interval, then **Previous gap** to return.
3. Compare it with the flat stretch at zero. The collector reported windows there and counted no records.
4. Choose **Inspect peak** to find the highest rate. Tap the chart or use the arrow keys to move between windows.

<p align="center">
  <img width="280" src="docs/images/coverage-mobile.png" alt="Oxblood phone view with the first gap selected. The tooltip reports five minutes without a usable window.">
</p>

Use **Theme** to switch between **Navy** (the default), **Oxblood**, **Light** and **System**. System follows your device and uses Navy in dark mode. The viewer remembers only your theme when browser storage is available. [Compare all three palettes](dashboard/README.md#screenshots).

## What you can check

- **Collection health** — Compare received datagrams, discarded traffic from other sources, invalid data and missing templates.
- **Traffic over time** — Change the time range and inspect records per second. Open **Window table** for raw counts.
- **Field coverage** — See how often records include IPv4, IPv6, VLAN and interface information.

The [viewer guide](dashboard/README.md) explains how the calculations work and how to open a [summary v1](docs/summary-v1.md) JSON Lines file. The viewer processes files in memory and leaves the originals on your device.

## Project status

5Tuple is in development. The [collector](collector/README.md) and offline viewer support a single-gateway pilot. By default the collector writes aggregate counts. Review the [privacy boundaries](docs/architecture/privacy.md) and [pilot runbook](docs/pilot.md) before collecting traffic. Detailed storage is off by default.

On a running service, [sign in to 5Tuple](dashboard/account/live/README.md) to open the [network overview](dashboard/pages/overview/README.md). Choose **Account** to check your role and session expiry or sign out. The [flow explorer](dashboard/pages/flows/README.md) requires permission to view flow detail and an API that provides it. Follow the [roadmap](https://github.com/StealthCat/5tuple/issues/1) for integration and release progress.

## Development

With Node.js 24, run the viewer tests from the repository root without installing packages.

```sh
node --test dashboard/tests/core.test.js
```

See [CI and local checks](docs/development/ci.md), the [dashboard assignment](docs/tasks/dashboard.md) and the [lab assignment](docs/tasks/lab.md). Keep the existing command names and environment variables exactly as documented.

Use synthetic data in tests and reviews. Keep site addresses, configuration, credentials, captures and live logs outside Git.
