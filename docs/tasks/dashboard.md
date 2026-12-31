# Agent A — offline pilot dashboard

Work in the private StealthCat/FlowWatch repository. Branch from main as `pilot/dashboard`. Own only `dashboard/**`. Read docs/summary-v1.md first. You can start from its synthetic example today. Do not edit the collector, shared contract, Compose or root files.

Build a self-contained browser dashboard that opens locally and accepts a user-selected JSON Lines file of summary v1 rows. No backend, network calls, analytics, CDNs, credentials or live network access. Include a clearly labeled synthetic demo with a realistic mix of healthy, idle, template warm-up and malformed data windows.

1. Show the selected time range, last receipt window, decoded records, received datagrams and template issues. Plot records per second using each window's actual duration. Distinguish zero from a gap. Show IPv4, IPv6, VLAN, interface and sampling evidence with the correct denominators.
2. Surface partial rows, invalid schemas and stale data clearly. Do not infer exact bandwidth, coverage or hosts. Render file data safely as text. Include keyboard navigation, light/dark themes and phone layouts.
3. Provide a README, repeatable parser tests and desktop/mobile screenshots with synthetic data. Check an all-idle file, a truncated last line, a fractional interval and an unsupported schema.

Return a reviewable branch or draft PR targeting main, the commit SHA, test results and outstanding questions. Do not merge, deploy, upload live logs or change infrastructure. If a field is missing, propose it in the review before changing the contract.
