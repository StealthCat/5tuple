# Quick start

[5Tuple](../../README.md) · [Setup guide](setup.md) · [Tested versions](setup.md#verification-record)

**Start offline.** The file viewer works with Git and a current browser. It runs without Docker, an account or a gateway. You can explore the whole example without sending any traffic.

Already have a private service? [Sign in](#sign-in-to-an-existing-service). To create one on a disposable Linux host, follow [Set up a private dashboard](setup.md#set-up-a-private-dashboard).

## Open the demo

```sh
git clone --depth 1 https://github.com/StealthCat/5tuple.git
cd 5tuple
git rev-parse HEAD
```

Open `dashboard/index.html` from the checkout using your browser's **Open file** command. Choose **Load synthetic demo** and leave the time range at **All data in file**. You should see **Synthetic demo**, **9,324** decoded records and **84** usable windows. The demo clock follows your browser, so the timestamps may differ.

![Offline viewer showing Gap 1 of 2. Markers identify Load synthetic demo, Previous gap and Next gap, the flat zero interval and Inspect peak.](images/setup/read-the-demo.png)

1. **Load synthetic demo** starts with invented counts. The two gaps and one partial row are deliberate. Expand **Line issues** to see what the viewer left out.
2. Choose **First gap** to highlight five minutes with no usable window. The same button now reads **Next gap**. Choose it to see the one-minute gap, then **Previous gap** to return. Both gaps mean the count is unknown.
3. **The flat blue line at zero** means the collector supplied windows with zero decoded records. In this stretch the receipt strip also shows no datagrams. That alone cannot prove the network was quiet.
4. **Inspect peak** selects the highest reported rate, 3.42 records per second. Use the arrow keys to inspect adjacent windows. Open **Window table** below the chart for exact counts.

Reload to clear the example. **Open summary file** also accepts [summary v1 JSON Lines](../summary-v1.md). The viewer reads the file in memory. It cannot create an account or start a collector.

## Sign in to an existing service

Use the private HTTPS address your operator supplied. If you followed the [loopback setup](setup.md#set-up-a-private-dashboard), open `https://127.0.0.1:8443` on that host after trusting its UI certificate authority. The illustration uses a fictional service with simulated responses.

![The live sign-in form is empty. Markers identify the service name, Sign in button and separate Open offline viewer link.](images/setup/first-sign-in.png)

1. **Check the service name** against the address you expected. Stop if the browser warns about the certificate.
2. Enter the local username and password created during setup. Choose **Sign in** to reach **Overview**. There is no default password. **Account** shows your role, expiry and sign-out control.
3. **Open offline viewer** returns to file-based exploration. It does not read the service's history.

## Verify collection

Choose **Collector**. Check **Last accepted datagram** and **Time covered**, then compare **Datagrams received**, **Refused**, **Missing templates** and **Records decoded**. Receiving UDP does not guarantee that a template arrived or that records decoded.

For a fresh loopback service, [send the synthetic fixture](setup.md#send-four-synthetic-datagrams) once. Expect **4 datagrams**, **3 templates** and **6 decoded records** in the history report. Subsequent idle windows should add time without increasing those counts. If you see a gap or only receipts, [diagnose the first failing step](setup.md#troubleshooting).

This guide tracks a development build. [Release-candidate verification](https://github.com/StealthCat/5tuple/issues/47) is still pending. Thanks to [@hdholm](https://github.com/hdholm) for suggesting these guides.
