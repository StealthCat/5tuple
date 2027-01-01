# Live account page

Sign-in, session details and sign-out for a running FlowWatch service (#107). It uses [local sign-in](../../../api/auth/README.md) through `/api/session` on its own origin. The [account preview](../index.html) is an offline demo with made-up accounts. The two share no code and do not link to each other.

Path: `account/live/index.html`, next to `shell/live.html`. A successful sign-in always leads to `shell/live.html`.

## Behavior

- **Passwords** are sent only in the sign-in request, only over HTTPS, and never from inside a frame. A page that refuses for one of these reasons sends nothing and does not listen to other tabs. The field is emptied as soon as the request starts. Nothing about the account goes into the address, history or browser storage. The page removes any query or fragment it was opened with and ignores it.
- **Looking at the session does not extend it.** The page looks again every 30 seconds while the account is shown. Only the "Stay signed in" button extends the session.
- **Sign-out** empties the page first, then asks the service. If the service does not confirm it, the page says that the person may still be signed in. Until the outcome is known, nothing else can ask for the session.
- **Other tabs** get a message without content on the `flowwatch-session` broadcast channel after a sign-in or sign-out, and then ask the service again.
- **Back** never shows an old account or a typed password. The page is emptied when it is left and reloads if the browser restores it.

| State | Desktop | Phone |
| --- | --- | --- |
| Sign in | [Light](screenshots/sign-in-1280.png) · [Dark](screenshots/sign-in-dark-1280.png) | [Light](screenshots/sign-in-390.png) |
| Wrong details | [Light](screenshots/error-1280.png) · [Dark](screenshots/error-dark-1280.png) | [Light](screenshots/error-390.png) |
| Signed in | [Light](screenshots/account-1280.png) · [Dark](screenshots/account-dark-1280.png) | [Light](screenshots/account-390.png) |

## For the server

Serve `dashboard/` and `/api/` from one HTTPS origin. Pass `Origin` and `Sec-Fetch-Site` through, and answer 502, 503 or 504 when the service is away. Send `X-Frame-Options: DENY` for the pages, because their built-in policy cannot forbid framing.

## Tests

From `dashboard/`, with Playwright set up as in the [dashboard README](../../README.md#tests):

```sh
node --test account/live/tests/session.test.js
node account/live/tests/browser.js
node account/live/tests/real.js
```

- `browser.js` uses a made-up service and no network. Add `--update` to refresh the screenshots.
- `real.js` also needs Go and OpenSSL. It builds the account command, the history command and the API, makes temporary accounts and a certificate, and opens both live pages through a small HTTPS front on loopback. It needs the account link in `shell/live.js`. There is no flow store, so an administrator's detail request ends with 503 and a viewer's with 403.

None of them runs in CI yet. The runner entry and the link in the live shell follow with the shell wiring. Only Chromium was used. Screen readers, password managers and the 30-minute and 12-hour limits in real time were not tested.
