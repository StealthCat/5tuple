# Live account page

Sign-in, session details and sign-out for a running 5Tuple service (#107). It uses [local sign-in](../../../api/auth/README.md) through `/api/session` on its own origin. The [account preview](../index.html) is an offline demo with made-up accounts. The two share no code and do not link to each other.

Path: `account/live/index.html`, next to `shell/live.html`. A successful sign-in always leads to `shell/live.html`.

## Behavior

- **Passwords** are sent only in the sign-in request, only over HTTPS, and never from inside a frame. A page that refuses for one of these reasons sends nothing and does not listen to other tabs. The field is emptied as soon as the request starts. Nothing about the account goes into the address, history or browser storage. The page removes any query or fragment it was opened with and ignores it.
- **Looking at the session does not extend it.** The page looks again every 30 seconds while the account is shown. Only the "Stay signed in" button extends the session here. In the live shell, a person's own click or key does, see below.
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

## In the live shell

`shell/live.js` connects this page to the overview, the investigation, the devices, the networks, conversations, protocols, the alerts and the collector page.

- **Links:** "Account" in the header, and "Sign in" wherever a page reports an ended session. The offline demo has neither.
- **Another tab signs in or out:** the shell at once hides its pages, closes dialogs, forgets the private selection, stops its requests and then reloads. Late answers and Back bring nothing back.
- **Activity:** a person's own click, pointer press or key sends `POST /api/session/activity`, at most once a minute per loaded page and only while the service last answered as signed in. Timers, refreshes, scrolling with the wheel, a held key and script events never do. The 12-hour end never moves.
- **A session that ends** clears the shell in the same way, also on a paused page nobody is at. While signed in, the shell reads `GET /api/session` every 30 seconds and when its tab comes back, one request at a time. That never extends the session. A browser may look less often in a background tab.
- **If the service can't be reached,** or does not answer, the page stays until the last known end of the session, then clears without waiting and says so. That end is the earlier of the idle and the 12-hour limit, measured with the service's clock. An older answer never moves it back. If no session was ever confirmed, it is 30 minutes after the first answer. After sleep, this is checked first. The cleared page does not reload by itself, unless the service confirms the sign-out: "Check again" does. Other failures change nothing.
- **A held key** is one sign of activity, also when it clicks a button again and again.
- **No reload loops:** a signed-out page does not look. If the session service says "signed out" before it ever confirmed a session, the read API must agree.

## Tests

From `dashboard/`, with Playwright set up as in the [dashboard README](../../README.md#tests):

```sh
node --test account/live/tests/session.test.js
node account/live/tests/browser.js
node account/live/tests/real.js
```

- `browser.js` uses a made-up service and no network. Add `--update` to refresh the screenshots.
- `real.js` also needs Go and OpenSSL. It builds the account command, the history command and the API, makes temporary accounts and a certificate, and opens both live pages through a small HTTPS front on loopback. There is no flow store, so an administrator's detail request ends with 503 and a viewer's with 403.

`tests/run.js` runs the first two, so CI does too. `real.js` needs its own job. Only Chromium was used. Screen readers, password managers and the 30-minute and 12-hour limits in real time were not tested.
