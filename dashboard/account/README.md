# Account and session preview

Open [index.html](index.html) from disk. Use only the synthetic details displayed on the page. Reload to restore the initial accounts. The [offline viewer](../index.html) and [navigation demo](../shell/index.html) still open directly without signing in.

This is an offline UI for #25. It uses [Current](../ui/README.md) and the shell's aggregate preview and view parser. The synthetic adapter simulates the [local account contract](../../api/auth/README.md) in one page. **Never enter real credentials.** The fixture keeps invented account values in JavaScript memory for this page only. Anyone with access to the page can manipulate the fixture. It provides no access control for a real service.

## Review the keyboard journey

1. Open [the collector view](index.html#page=collector&minutes=15&zone=UTC&end=29935545). Enter a sample username, Tab to the password and press Enter to submit. Focus moves to the collector heading. A failed attempt clears and focuses the password field.
2. As **alex**, Tab to Accounts and press Enter. Open Edit sam, change the role and choose Review change. Focus moves to Cancel. Escape returns to the original control. Repeat and choose Confirm change to save. Add, disable, delete and password changes also require confirmation.
3. Sign out and sign in as **sam**. The new role controls the navigation. An ordinary viewer can read summaries and change their own password. Account management requires the admin role and the server's manage_accounts permission. Source access, exports, detailed records and notifications stay unavailable.
4. After 30 minutes of inactivity or 12 hours total, sign in again. The app retains only the previous aggregate page, duration, zone and optional fixed end. The directory, editor, form values and account identity are cleared. Explicit sign-out resets to the default overview. Need help signing in? expands the local recovery guidance.

| State | Desktop | Phone |
| --- | --- | --- |
| Login | [Light](screenshots/login-1440.png) · [Dark](screenshots/login-dark-1440.png) | [Light](screenshots/login-360.png) · [Dark](screenshots/login-dark-360.png) |
| Incorrect credentials | [Desktop](screenshots/error-1440.png) | [Phone](screenshots/error-360.png) |
| Directory | [Desktop](screenshots/accounts-1440.png) | [Phone](screenshots/accounts-360.png) |
| Confirmation | [Desktop](screenshots/confirm-1440.png) | [Phone](screenshots/confirm-360.png) |
| Permission denied | [Desktop](screenshots/denied-1440.png) | [Phone](screenshots/denied-360.png) |
| Session ended | [Desktop](screenshots/expired-1440.png) | [Phone](screenshots/expired-360.png) |

## Session boundary

- The login form uses username and current-password autocomplete fields. The password editor uses current-password and new-password. Native form submission and network requests are blocked by the page policy.
- Only the shell's allowlisted aggregate view enters the URL. The app never writes credentials or session data to browser storage. The shared UI may save the theme. Real browser password managers remain under the user's control.
- Activity comes from trusted key and click events at most once per minute. The ten-second check and visibility changes read session state without extending it. A warning appears in the final two minutes. A 401 clears protected content. A 403 on account management returns to an allowed summary with an explanation.
- The adapter models role changes, revocation, the last enabled admin, per-name delay, own-password rotation and a single active session. It has no real cookies, hashing, network calls, shared client throttling or concurrent sessions. Live integration must use the server's protected routes and authorization checks, including at write time. The fixture's externalChange method only simulates another operator in tests.

## Verification

From the repository root with Node 24 and the [dashboard Playwright setup](../README.md#tests), run

```sh
node --test dashboard/account/tests/session.test.js
node dashboard/account/tests/browser.js
```

The browser check uses offline Chromium with a controlled clock at 320, 360, 768 and 1440 CSS pixels. It exercises login, recovery, role changes, denied requests, confirmation and cancellation, password change, explicit logout, idle expiry, revocation during editing, focus, URL cleanup and storage. Append `--update` to the browser command to refresh the 360 and 1440 px PNGs intentionally.

Run these commands separately while #74 owns shared suite registration. Other browser engines, physical devices, assistive technology, password manager extensions and real HTTP sessions remain unverified.
