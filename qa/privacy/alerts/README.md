# Alerts on the assembled stack

Checks the alert inbox with the real API program, sign-in, summary history and alert evaluation behind the live dashboard. Part of #44. The alert-to-chart journey also counts for #43. Synthetic data only.

```sh
node qa/privacy/alerts/run.js
```

Needs Linux, Go, OpenSSL, Node and Playwright with Chromium. `FW_BROWSER` names another Chromium. Takes about a minute, uses loopback and a temporary folder, and removes both the processes and the folder. It prints fixed text and counts only. `DEBUG=1` adds error details, which can hold made-up values. CI does not run it yet.

| Policy test | What is checked |
| --- | --- |
| P1, in part | A damaged state stops evaluation. Changes get 503, the file stays as it is and the rest of the API works |
| P2 | Every alert route as anonymous, viewer and administrator. Same denial for real and invented alerts. Foreign origin. Sign-out and demotion while a request is arriving. Disabled account. Flow details give both roles the fixed 403 |
| P3 | Markers in names, passwords, unknown summary fields and rejected input, searched as text, URL, base64 and hex in alert answers, the service log, the alert state, the history and the browser's storage, address and history. Sign-out from another tab, then Forward and Back to pages that had shown data |
| P4, in part | Switched off: no alert routes, and the page says that this is no sign of health |
| P6, in part | Early deletion removes the measurements from the open page after Refresh, the answers and the state file, also after a restart |
| #43 | Seeded windows open the expected alerts. The evidence, the chart's request and answer, and the exact "Datagrams received" figure match them, at 1280 and 390 px. Viewer without controls. Acknowledgment seen in another browser and after a restart |

**Done by hand:** the service writes its alert state once, then the times in it are moved 13.5 hours back, so that the next start catches up as after downtime. A new state judges nothing that happened before.

**Not covered:** the Compose profiles and their proxy, rotated logs, backups and restores, natural expiry at its exact time, full disks, flow details, notifications, other browsers, real devices and screen readers. Files come from a small test server, not the packaged dashboard.
