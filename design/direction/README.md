# FlowWatch visual direction

**Recommendation for #9 · Current.** Review the two approaches below and decide whether to use Current for #10. This proposal leaves the pilot and the shipping dashboard unchanged.

Open [index.html](index.html) from a local checkout. The **Synthetic demo** control switches studies, theme, data profile and collector state. No build, server, account, network, imported files or stored preferences are involved. All observations, device names and identities are invented. The clock is frozen at 14:00 UTC on 1 December 2026.

## Compare the same hour

| Current · recommended | Ledger |
| --- | --- |
| [![Current overview with a teal trace and adjacent collector status](screens/overview-desktop-light.png)](screens/overview-desktop-light.png) | [![Ledger overview with a fixed rail and indigo minute bars](screens/ledger-desktop.png)](screens/ledger-desktop.png) |
| [Current on a phone](screens/overview-phone-light.png) | [Ledger on a phone](screens/ledger-phone.png) |

Both studies show 1,661,100 decoded records, a peak of 1,284 records/s in the minute starting at 13:42 and 60 received windows. Compare how easily you can locate the peak, check coverage and identify the leading source.

| Criterion | Current | Ledger |
| --- | --- | --- |
| Readability | The solid trace exposes the rise and recovery. Separate dashes identify the prior period. | One bar per minute makes individual buckets clear. The comparison line crosses many solid bars. |
| Contrast | Teal on white measures 3.58:1. The violet comparison measures 3.87:1. Line styles also distinguish them. | Indigo on warm paper measures 5.84:1. The amber line measures 3.80:1 against paper but loses separation over indigo. |
| Density | 60 px source rows leave room for a name and an address. The top bar preserves horizontal space for both time series and health. | 48 px rows and a shorter plot fit the full overview inside a 960 px desktop viewport. The 216 px rail takes space from the chart. |
| Character | The paired paths in the [mark](mark.svg), deep teal header and continuous trace give the product a recognizable shape at small sizes. | A serif heading, squared corners and tabular list recall a printed operations report. |

Choose **Current** for the first investigation. An operator can follow the changing rate while checking collector coverage in a separate strip. Ledger's tighter rows are worth testing later in long tables. These are design judgments awaiting review and user testing.

## Walk through Current

1. Select **Investigate peak** on the overview. The time range narrows to 13:40–13:45 UTC. The comparison becomes the preceding five minutes.
2. In **Investigation**, follow the Studio Mac link or select one of its rows. This source accounts for 179,852 of the 285,480 records in the selected interval, about 63%. The ten rows are illustrative examples, so counting them cannot reproduce that share.
3. On **Studio Mac**, check the time-scoped name source and confidence, source rate, peers and protocol mix. **View matching flows** keeps the interval and applies the source filter. **Reset** clears the filters and restores the hour.

| Screen | Desktop light | Desktop dark | Phone light | Phone dark |
| --- | --- | --- | --- | --- |
| Overview | [Light](screens/overview-desktop-light.png) | [Dark](screens/overview-desktop-dark.png) | [Light](screens/overview-phone-light.png) | [Dark](screens/overview-phone-dark.png) |
| Investigation | [Light](screens/investigate-desktop-light.png) | [Dark](screens/investigate-desktop-dark.png) | [Light](screens/investigate-phone-light.png) | [Dark](screens/investigate-phone-dark.png) |
| Device | [Light](screens/device-desktop-light.png) | [Dark](screens/device-desktop-dark.png) | [Light](screens/device-phone-light.png) | [Dark](screens/device-phone-dark.png) |

### Evidence and states

- **[Healthy](screens/overview-desktop-light.png)** shows receipt time and one segment per received minute. A complete strip describes window availability. Sampling and loss before receipt remain unknown.
- **[Degraded](screens/degraded.png)** breaks the trace and hatches four absent minutes. The coverage label and missing segments remain visible without color. A separate warning counts datagrams referencing unknown templates. Open **Check collector** for the next checks. A gap alone cannot diagnose a restart.
- **[Empty](screens/empty.png)** removes totals and plots and suggests checking the listener and export destination. A measured idle window would sit on the zero baseline.
- **[Aggregate only](screens/aggregate.png)** replaces rankings and protocol mix with field coverage. Investigation and device routes explain why detail is unavailable. [Summary v1](../../docs/summary-v1.md) provides counts and timing only. Plot decoded records divided by actual window duration, including short windows. Never interpret this rate as bandwidth.
- **Synthetic detail** illustrates a possible approved admin experience, including synthetic DHCP and inventory evidence. Protocol and peer mixes are illustrative. This prototype implements no authentication or permissions. The [privacy proposal](../../docs/architecture/privacy.md) keeps real detail off by default and requires independent server-side controls for detail and identity.

## Handoff for Current

| Role | Light | Dark |
| --- | --- | --- |
| Page / panel / rule | `#F3F6F6` / `#FFFFFF` / `#DEE7E7` | `#0C181C` / `#132529` / `#2B4246` |
| Header | `#0B2C31` | `#091519` |
| Primary / secondary text | `#112C31` / `#52696F` | `#ECF6F5` / `#ABC1C3` |
| Action / focus | `#007565` / `#5472DE` | `#6EEACA` / `#8E9FFF` |
| Observed / prior | `#009980` / `#8773D3` | `#44D9B5` / `#B29BF8` |
| Healthy text / fill | `#08734F` / `#E1F7ED` | `#7BEDA7` / `#193D32` |
| Warning text / fill | `#854805` / `#FFF2D3` | `#FFDA8F` / `#42321E` |

Primary and secondary text against their panels measure 14.70:1 and 5.82:1 in light mode, 14.40:1 and 8.42:1 in dark mode. Ratios compare solid token pairs. They do not certify the entire interface.

- **Type.** Segoe UI with a system sans fallback and tabular numerals. Desktop uses 36 px totals, 32 px page headings, 18 px section headings and 14 px rows. Phone uses 29, 26, 17 and 13 px respectively. Use weight 600–650 for labels and key numbers. Reserve 11–12 px for axes and supporting labels.
- **Space.** Center up to 1,232 px of content, with 40 px outer gutters and 20 px between panels. Use 25 px panel padding and 16 px corners. At 900 px stack the panels and move navigation below the brand. At 700 px group each flow into source, destination and time lines. At 600 px use 14 px gutters and gaps, 17 px padding and 13 px corners.
- **Iconography.** Use a 24-unit grid, 1.8-unit rounded outline and 16–19 px rendered icons. Pair status icons with text. Reserve the two solid, offset paths for the mark. Display it at 36 px on desktop and 30 px on phones.
- **Interaction.** Use a 3 px focus outline with a 2 px offset. Preserve keyboard focus when closing a dialog. Use 140 ms color changes on buttons, with no transition for reduced motion. Keep data updates and gap boundaries stationary.

## Reproduce the evidence

From the repository root, use Python 3.10+ in a virtual environment with Google Chrome installed. The script rewrites only the PNGs in this directory's `screens/` folder. Font rendering varies by platform.

```sh
python -m pip install playwright==1.66.1
python design/direction/check.py
```

The check captures desktop (1440 × 960) and phone (390 × 844) full pages. It probes overflow at seven additional widths from 320 to 1280 px, flags script errors and remote requests, and exercises the peak, source filter, reset, theme, keyboard activation, dialog focus, aggregate restrictions and missing data. Cross-browser checks, assistive technology testing, live services and production UI work remain outside this study.
