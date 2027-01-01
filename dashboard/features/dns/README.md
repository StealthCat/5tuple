# DNS lookups

Shows the [lookup timeline](../../../features/dns/README.md) for an address or a flow.

[Blockinator today](screenshots/no_answers-1280.png) · [Phone](screenshots/no_answers-390.png) · [Cut off, with a gap](screenshots/timeline_cut-1280.png) · [Several names, invented answers](screenshots/ambiguous-1280.png)

`preview.html` opens from disk and shows made-up answers without any request. The page is not in the live shell or the dashboard test runner yet.

## For the shell

```js
const view = FlowDNS.create(element, { read });
view.show(request);   // calls read(request, signal)
view.leave();         // cancels, and clears everything
```

- `read` returns the service's answer, or `{ state: 'signed_out' }` or `{ state: 'forbidden' }`.
- Call `leave()` on navigation, sign-out and session end. Closing the page does it too. An answer that arrives later is dropped.
- Keep addresses and names out of the URL. The page stores nothing.

## Checks

From `dashboard/`, with Playwright available:

```sh
node --require ./tests/offline.js features/dns/tests/browser.js
```

Add `--update` to refresh the screenshots. The answers in `tests/answers.js` are written by the Go tests, which fail if the two differ.

Not tested: browsers other than Chromium, and screen readers.
