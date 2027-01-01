# Conversations

Open [preview.html](preview.html) locally for the synthetic preview. It loads the shared client helpers and an in-memory API double. The broader search reports the intended handoff without leaving the preview.

## Reading the map

A peer is a distinct opposite address relative to one focus IP. Rank by records or reported byte or packet deltas, then break ties by canonical address text. Top 3, 6 and 12 use the same numbered rank positions. Changing the metric can change ranks. Sorting the equivalent list leaves the graph alone. Select a number or list entry to focus its groups. Dashed edges lack a matching reverse tuple.

A group requires the same source ID, IP family, focus address and port, peer address and port, and protocol. Incoming records swap socket order before matching. Repeated observations can span multiple sessions. NAT evidence or missing tuple fields isolate a record. Self traffic and missing peers have separate evidence outside peer totals. Inspect **Exact contributors** for IDs, observation times and complete rows in this snapshot. The broader Flows action retains endpoint, filters and range across groups. API v1 cannot target an exact ID set or source.

Observation time includes the start and excludes the end, to nanoseconds. Counts use unique record IDs, conflicting repeats reject the snapshot. Reported decimal deltas sum as integers without scaling or substituting totals. Missing counters stay unknown. Percentages truncate to hundredths of a percent and use reported totals across grouped rows only. A missing or zero denominator has no share.

Each search checks access before each page, with up to 25 explicit pages of 200 records. Partial coverage and further pages limit conclusions. Refresh starts a fresh snapshot. Page departure, access failure, expiry or handoff clearing discards the previous results. Revocation is detected on the next check or shell clear.

Peer detail pages through 10 groups at a time and each open group shows up to 20 contributors per page. First, Previous, Next and Last move within the loaded snapshot. Changing peer or leaving the page discards local positions. The broader search stays above these controls.

## Checks from the repository root

Use the dashboard's Node, Playwright and Chromium installation.

```sh
node --test dashboard/features/conversations/tests/model.test.js
node --require ./dashboard/tests/offline.js dashboard/features/conversations/tests/browser.js
```

Append `--update` to the second command to regenerate [desktop](screenshots/1440.png) and [phone](screenshots/390.png) captures.

## Pending shared registration

Load conversations.css and then model.js and conversations.js after FlowApi, FlowHandoff and FlowFilters. Keep preview.html and tests out of the shell. Instantiate `FlowConversations.create(host, {api, handoff, investigate})` once with the live shell's shared handoff and broader Flows callback. Call `draw(view, shownEnd)` with the server-derived end minute and `leave()` on departure. The shell owns navigation, refresh and sign-out clearing. The dashboard runner entry uses `{ name: 'conversations', dir: 'features/conversations', unit: 'model.test.js', capture: 'flag' }` during the coordinated #1 pass.
