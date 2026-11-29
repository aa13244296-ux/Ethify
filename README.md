# Ethify

Ethify is a free, open-source multi-WAN connection manager and multi-thread downloader for Windows and Linux. It can use Wi-Fi, Ethernet, or USB-tethered adapters together for supported parallel transfers, including HTTP(S) byte-range downloads and separate torrent peer connections. Its local proxy and Windows router distribute separate network flows; Ethify does not bond a single TCP connection or promise lower gaming ping.

**Download:** [Latest release and installers](https://github.com/aa13244296-ux/Ethify/releases/latest) · [Roadmap](ROADMAP.md)

## Run Ethify on Windows

1. Download and run the Windows x64 setup installer from the [latest release](https://github.com/aa13244296-ux/Ethify/releases/latest).
2. Launch Ethify from the Start menu or desktop shortcut and approve the Windows UAC prompt; administrator rights are needed for the system-wide Wintun router.
3. The Ethify desktop app opens in its own window. Closing the window hides Ethify to the notification area beside the clock; click its tray icon to reopen it, or right-click and choose **Exit** to shut it down. Leave **System-wide local router** off until you intentionally want to route IPv4 traffic through Ethify.

![Ethify Windows dashboard](docs/screenshots/ethifi-dashboard.png)

To build the packaged app from source:

```powershell
.\scripts\build-windows.ps1
.\dist\Ethify-1.2.0-windows-x64\Ethify.exe
```

The setup installer automatically adds inbound and outbound Windows Defender Firewall rules for Ethify and removes them on uninstall. Portable ZIP users can add the same rules in **Options → Network / Diagnostics → Allow in Windows Firewall** and approve the UAC prompt.

For UI development, start Ethify and then run `npm ci` and `npm run dev` from `ui_source`; Vite serves at `http://localhost:5173`.

The Windows app uses an embedded WebView2 window with Ethify's own name and icon rather than opening an Edge app window. Windows may show an "Unknown publisher" warning because this build is not code-signed; the publisher identity can only be verified with a trusted signing certificate.

## Run Ethify on Linux

The Linux installer is a Debian/Ubuntu `.deb` package available from the [latest release](https://github.com/aa13244296-ux/Ethify/releases/latest). Install it with:

```bash
sudo apt install ./ethify_*_amd64.deb
```

Then launch **Ethify** from your desktop's application menu. The package installs the dashboard, direct HTTP(S) range downloads, torrents, and relay client. Linux adapter meters read the kernel's per-interface byte counters. Ethify binds outgoing transfer sockets to selected physical adapters; if Linux denies interface binding, the transfer reports the socket error instead of silently using another route. The system-wide Wintun router remains Windows-only.

```bash
make client-linux
./bin/ethify-client-linux-amd64
```

Direct downloads can use one active physical IPv4 adapter; select two or more to distribute ranges across links. The server must support HTTP byte ranges and be reachable over every selected adapter. Linux torrents distribute separate peer connections over selected adapters; one peer connection is not split. The system-wide Wintun router remains Windows-only.

## Local multi-adapter proxy

Enable **Local Multi-Adapter Proxy** in the dashboard to listen on SOCKS5 `127.0.0.1:1080` and HTTP `127.0.0.1:8080`. Select at least two active adapters in the Networks list; while the proxy is running, those selections update its pool. If an adapter disconnects, Ethify removes the stale path and keeps the proxy on any remaining selected adapter, but it no longer combines bandwidth. Configure an application to use one of the displayed proxy addresses. New TCP connections are distributed across the selected adapters, with failed paths temporarily deprioritized.

On Windows, the **Windows user proxy** toggle starts the local HTTP proxy if needed, saves the current per-user Internet Settings values, and points proxy-aware applications at `127.0.0.1:8080`. Ethify restores the saved settings on a graceful exit or next startup after a crash, and leaves later user changes untouched.

This is a local connection-balancing proxy, not a system-wide tunnel: applications must support SOCKS5 or HTTP proxy settings, UDP is not proxied, and an established connection cannot move to another adapter after it resets. It distributes separate connections; it does not combine the bandwidth of one TCP connection.

The dashboard's **Launch App via Proxy** control starts a selected executable with `HTTP_PROXY=http://127.0.0.1:8080`, `HTTPS_PROXY=http://127.0.0.1:8080`, and `ALL_PROXY=socks5h://127.0.0.1:1080` in its child environment. The local proxy must be running first. The Steam preset locates the installed Steam executable from its Windows registry entry or standard Program Files locations. Environment variables are advisory: applications must honor them, and Steam may ignore them. This does not intercept traffic or guarantee that an app uses the proxy.

Ethify deliberately does not install a packet-divert driver or hook game sockets for transparent per-app interception. Games with anti-cheat software can treat socket interception as suspicious; use the Windows user proxy only for applications that honor the operating-system proxy setting.

## System-wide adapter speed meter

**Internet speed by adapter** reads operating-system interface counters once per second on Windows and Linux. It reports download and upload rates per active physical adapter for all applications. These measurements show which active adapter is carrying traffic; they do not mean Ethify is aggregating another app's connections or combining a single transfer.

The app-usage panel under the download speed chart reports current IPv4 TCP data rates by process and adapter. Windows only exposes these per-connection counters for TCP; UDP traffic appears in the adapter totals above but cannot be attributed to an application in this panel.

## Combine a download

1. Keep both Wi-Fi and Ethernet connected.
2. Leave both adapters enabled in Ethify's Networks list.
3. Paste a direct file URL and choose **Add to queue**. One adapter works for a normal transfer; two or more selected adapters distribute byte ranges across links.

Ethify probes each selected adapter before starting. The server must support HTTP byte ranges and be reachable over both connections; otherwise Ethify reports the problem instead of silently downloading over just one link. The dashboard reports actual bytes and rates per adapter.
If an adapter fails during a ranged download, Ethify retries the affected chunk over another selected adapter instead of aborting the whole download.

Downloads can be paused and resumed from the **Downloads** tab, including after Ethify closes or Windows restarts. Partial files remain in the output folder; private checkpoints are stored in Ethify's per-user resume folder (or a hidden `.ethifi-resume` folder for a custom output folder). Only completed byte ranges are kept; an interrupted range is downloaded again. Resume requires the server to still provide the same file and support byte ranges.

## Catch browser downloads

The Chromium extension works with Brave and other Chromium browsers on Windows and Linux. On Linux, the `.deb` includes it at `/usr/share/ethify/browser-extension`; on Windows, Ethify shows the exact `browser-extension` folder in **Options → Browser Integration**. In Brave, open `brave://extensions`, enable **Developer mode**, choose **Load unpacked** with that folder, then copy the displayed extension ID into Ethify and click **Register Brave/Chrome Extension ID**. Registration writes the per-user Native Messaging host entries for Brave, Chrome, and Edge; no manual registry edits or Administrator privileges are required. The extension is not automatically enabled. **Catch supported downloads** is enabled by default after loading; use the extension popup to turn it off. Ethify must be running at `http://127.0.0.1:18889`.

The extension hands off supported direct HTTP(S) downloads with the browser's Cookie, Referer, and User-Agent headers sent to Ethify's loopback service. Ethify tests range support on selected adapters, falls back to a single-stream download when ranges are rejected, and the extension cancels Brave's original transfer as soon as Ethify accepts the handoff. If Ethify rejects the URL or cannot start, the browser download continues. Direct `.torrent` file downloads are handed to Ethify's torrent queue; if Ethify is unavailable, the browser download continues. Redirects use Go's standard sensitive-header forwarding rules. Magnet links and magnet-page navigation are not intercepted.

The **Torrents** tab accepts magnet links and direct HTTP(S) `.torrent` URLs. Ethify binds outgoing TCP peer connections across the selected adapters to distribute separate peer transfers; an individual peer connection is not split. DHT and UDP tracker discovery use one selected adapter, IPv6 and incoming peer connections are disabled, and Ethify does not upload or seed. Torrent data is saved in the current user's `Downloads` folder. Active torrents are paused when Ethify closes; saved metainfo and downloaded pieces are reused when resumed. Discarding resume data does not delete downloaded torrent files.

## System-wide local router

On Windows, run Ethify as Administrator and enable **System-wide local router** to route IPv4 traffic through a local Wintun adapter and a gVisor TCP/IP stack. Ethify opens separate outbound TCP and UDP flows directly over the active physical adapters, selecting the adapter with the lowest recent egress throughput and then the fewest active flows. The dashboard reports router egress flows and measured rates per adapter. A failed adapter is deprioritized for four seconds before it is probed again. The router supports up to 512 concurrent live egress connections and closes TCP flows after 30 seconds without successful I/O. Optional per-adapter rate caps limit combined upload and download traffic routed through Wintun on that adapter; direct traffic outside the router is unaffected, and zero means unlimited. The router does not use a remote relay. At least two active IPv4 adapters are required to start. The feature must remain off unless deliberately enabled, and it cannot run at the same time as the relay tunnel.

This is per-connection load balancing, not bonding one connection. If Steam opens several independent TCP flows while the router is active, Ethify can place those flows on different adapters; a single Steam flow cannot be split and Steam may instead be limited by its CDN, account, or network policy. ForceBindIP-style process binding selects one interface for a process and does not itself merge link speeds, so Ethify keeps multi-adapter routing at the flow level rather than pinning Steam to one link. If an adapter disconnects, established flows using it can fail; new flows can use the remaining active adapter. IPv6 traffic is not included in this IPv4 router. The split-default routes are temporary (not persistent); Ethify removes stale routes from a prior crashed session before starting, and removes its routes when the switch is turned off or Ethify exits. Flow workers and outbound dials are bounded to limit resource use during connection churn.

## Ownership

Ethify is owned by A2L and made by A2L. Third-party license notices are preserved in [LICENSE](LICENSE).
