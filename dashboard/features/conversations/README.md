# Conversations

Open [preview.html](preview.html) locally for the synthetic preview. It loads the shared client helpers and an in-memory API double. The broader search reports the intended handoff without leaving the preview.

## Reading the map

A peer is a distinct opposite address relative to one focus IP. Rank by records or reported byte or packet deltas, then break ties by canonical address text. Top 3, 6 and 12 use the same numbered rank positions. Changing the metric can change ranks. Sorting the equivalent list leaves the graph alone. Select a number or list entry to focus its groups. Dashed edges lack a matching reverse tuple.

A group requires the same source ID, IP family, focus address and port, peer address and port, and protocol. Incoming records swap socket order before matching. Repeated observations can span multiple sessions. NAT evidence or missing tuple fields isolate a record. Self traffic and missing peers have separate evidence outside peer totals. Inspect **Exact contributors** for IDs, observation times and complete rows in this snapshot. The broader Flows action retains endpoint, filters and range across groups. API v1 cannot target an exact ID set or source.

Observation time includes the start and excludes the end, to nanoseconds. Counts use unique record IDs, conflicting repeats reject the snapshot. Reported decimal deltas sum as integers without scaling or substituting totals. Missing counters stay unknown. Percentages truncate to hundredths of a percent and use reported totals across grouped rows only. A missing or zero denominator has no share.

Each search checks access before each page, with up to 25 explicit pages of 200 records. Partial coverage and further pages limit conclusions. Refresh starts a fresh snapshot. Page departure, access failure, expiry or handoff clearing discards the previous results. The visible live page also rechecks access every 30 seconds with the session check and on return to the tab, including for paused ranges. These checks request no flow rows and send no session activity. A failed access check hides the form and offers a manual retry with the same endpoint and range. Withdrawal clears the selection and cancels pending work.

Peer detail pages through 10 groups at a time and each open group shows up to 20 contributors per page. First, Previous, Next and Last move within the loaded snapshot. Changing peer or leaving the page discards local positions. The broader search stays above these controls.

## Checks from the repository root

Use the dashboard's Node, Playwright and Chromium installation.

```sh
node --test dashboard/features/conversations/tests/model.test.js
node --require ./dashboard/tests/offline.js dashboard/features/conversations/tests/browser.js
```

Append `--update` to the second command to regenerate [desktop](screenshots/1440.png) and [phone](screenshots/390.png) captures.

## Live registration

Use Enter or View peers to submit an endpoint. Editing the field leaves the active search unchanged. Pause, Resume and the next live minute refresh the submitted endpoint or the endpoint brought from Investigate. A draft alone sends no flow query. Reactivating the current view rechecks access without repeating the search. Leaving Conversations, replacing the selection or losing access clears both the draft and the active search.

Open Conversations between Networks and Alerts in the live shell. Choose a single endpoint or bring one from Investigate. The page checks access before showing the form and again before each read. The shell owns the range, refresh, selection and sign-out clearing. The preview and its fixtures stay outside the live page.

An expired or repeated cursor clears the result. A timeout and a service refusal have separate messages. A 503 can occur during the access check before any flow query. For a flow query it can also mean unavailable storage or a range above the 50,000-event pre-filter limit. Neither error triggers a shorter search. Change the range explicitly to narrow it.

The dashboard unit and browser runners include this feature. The browser suite also exercises the live shell with intercepted requests at 320, 390, 960, 961 and 1440 pixels. The live account suite holds a flow reply through cross-tab sign-out.
