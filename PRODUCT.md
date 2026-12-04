# Product

<!-- impeccable:product-schema 1 -->

## Platform

adaptive

## Users

Desktop users on Windows, Linux, and macOS who want to manage downloads and route traffic across Wi-Fi and Ethernet, with clear visibility into which adapters and processes are using bandwidth.

## Product Purpose

Splixo is an internet manager for Windows. It can accelerate supported HTTP downloads by fetching separate byte ranges over multiple network adapters, manage resumable downloads and torrents, and route separate connections across adapters. Its per-connection router does not split a single arbitrary TCP/UDP connection; true multipath bonding requires a compatible remote relay.

## Positioning

Splixo focuses on practical controls and transparent network behavior: show measured traffic by adapter and process, use multiple links when the transfer or application supports it, and explain when a feature distributes separate connections rather than combining one connection's bandwidth.

## Operating Context

Splixo runs as a native desktop window on Windows, Linux, and macOS. The Go client hosts the dashboard locally, and the platform's embedded web view renders it (WebView2 on Windows, WebKit on macOS, and WebKitGTK on Linux). Linux builds require GTK and WebKitGTK development libraries. System-wide routing requires elevation or equivalent privileges and is off unless deliberately enabled.

## Capabilities and Constraints

- Multi-adapter HTTP(S) downloads using parallel byte-range requests when the server supports ranges and is reachable over the selected adapters.
- Pause, resume, and persisted download state for supported HTTP downloads and torrents.
- A local multi-adapter proxy that distributes separate TCP connections across selected adapters.
- Per-adapter traffic measurements where native platform counters are supported; per-process measurements are currently Windows-specific.
- Optional system routing where a platform backend is available; routing distributes separate outbound flows across active physical adapters.
- Chromium browser-extension support for handing supported downloads to Splixo.
- A frameless native desktop window, system tray, notifications, and native file dialogs on supported desktop platforms.
- No claim that a single arbitrary connection (such as one Steam transfer) is bonded across links; a compatible multipath relay is required for that behavior.

## Brand Commitments

- **Brand Name**: Splixo
- **Brand Mark**: A cyberpunk-inspired S-shaped network glyph with layered neon cyan, electric-blue, and violet light trails on a deep navy tile, used consistently in the application and Windows icon.
- **Aesthetic Direction**: Calm, readable dark interface with clear status and measured network information; the brand mark carries the neon-circuit character.

## Evidence on Hand

- Splixo application artwork and Windows icon in `assets/`.
- Native desktop shell in `cmd/ethify-client/` and application artwork in `assets/`.
- Local dashboard endpoints for status, downloads, torrents, traffic, adapters, and routing.

## Product Principles

1. **Evidence Over Marketing**: Show measured transfer and adapter rates; do not imply that separate connections are one bonded connection.
2. **User Control**: Keep system-wide routing opt-in and explain its administrator requirement.
3. **Reliable Recovery**: Preserve supported download progress across pauses, exits, and restarts.
4. **Clear Identity**: Use Splixo as the product name and logo; retain legacy repository, module, executable, and storage identifiers only where changing them would break upgrades or integrations.
