# Ethify Morning Report

## Milestone status

The Master Router, elevation, Wintun packaging, native desktop UI, and local Windows package work completed for this local milestone. GitHub was not contacted; no push or remote branch update was performed.

## Master Router and elevation

- Changed the Windows application manifest from `requireAdministrator` to `asInvoker`, so normal transfers and the desktop UI start without unnecessary elevation.
- Added a Windows `ShellExecuteW(..., "runas", ...)` relaunch path to both the desktop bridge and the `/api/relaunch-admin` fallback.
- The router toggle now refuses activation only when elevation is actually required and leaves explicit Wintun or permission reasons in the UI.
- Added an inline Router elevation banner with a **Restart as Administrator** button.
- Lowercased and normalized elevation/Wintun error reporting for clear staticcheck and desktop presentation.
- Added unit coverage for router network validation and activation failure reporting.

## Wintun packaging

- The build script now copies `pkg/client/wintun_amd64.dll` as `wintun.dll` next to `Ethify.exe`.
- The portable ZIP, local output folder, and release workflow include the DLL beside the executable.
- Wintun resolution continues to support the executable directory, `bin/amd64`, embedded fallback extraction, and a current-working-directory fallback.
- The Wails production build is explicitly tagged `production`.

## Desktop UI

- Startup remains on **All Transfers**.
- Multi-WAN Router view hides the transfer inspector and gives the router dashboard the full content height.
- The title bar has Ethify icon/title/Router status at the left and native controls at the right.
- The title bar and menu span the window width; the menu stays left-aligned and the action toolbar is centered.
- The persistent status bar reports Ethify-only active HTTP/torrent download and upload rates; the Router summary separately shows system-wide rates.
- Separated the All Transfers table from the hidden legacy download overview so the table fills the workspace.
- The sidebar separates collapsible **Direct Downloads** and **Torrents** sections, nests collapsible **Categories** under Direct Downloads, and pins **Network** above the status bar.
- Sidebar rows are 28px, single-line, ellipsized, and now have a keyboard/pointer-draggable splitter with a 160-320px range.
- Transfer and torrent tables have sortable headings, resizable column grips, persistent selection, and clear 30px rows.
- Added Name, Size, Status, Progress, Speed, ETA, Connections, and Added columns as available in the respective table flows.
- The context menu covers open/open-folder, resume/pause/stop, refresh URL, copy source, properties, and remove.
- Properties now opens a native-style modal instead of only changing the inspector tab.
- Transfer and torrent Added timestamps are persisted/restored in download and torrent resume records.
- Removed the inline URL and magnet/torrent entry rows so both transfer tables use the reclaimed space.
- Toolbar, File menu, and Ctrl+U/Ctrl+T now open dedicated add dialogs; URL probing/confirmation and the native `.torrent` picker remain intact.

## HTTP, restart, and torrent hardening

- Bound HTTP probe and download sockets now retry unbound when adapter-specific dialing fails with socket access-denied/WSAEACCES errors; other dial errors remain unchanged.
- Existing HTTP range fallback, 416 range recovery, stale-address refresh, partial-file checkpoints, and app-restart resume paths remain intact.
- Resume records now preserve Added timestamps and use partial-file mod time as a fallback.
- Torrent resume records now preserve Added timestamps and use resume-record mod time as a fallback.
- No VPN or proxy feature additions were made; work remained scoped to existing routing and UI behavior.

## Verified

- `npm run build`: passed.
- `npx tsc --noEmit`: passed.
- `go test ./...`: passed.
- `go vet ./...`: passed.
- `golangci-lint run --timeout=5m`: passed with zero issues.
- Impeccable UI detector: passed.
- Windows production cross-build (`CGO_ENABLED=0`): passed.
- Linux headless cross-build (`CGO_ENABLED=0`): passed.
- macOS arm64 headless cross-build (`CGO_ENABLED=0`): passed.
- Local portable package rebuilt: `D:\Ethifi\dist\Ethify-1.2.0-windows-x64`.
- Portable ZIP: `D:\Ethifi\dist\Ethify-1.2.0-windows-x64.zip`.
- Portable ZIP SHA-256: `1FDC6573B7894E0F8D20EE54ED75A06FF3795FA324672C671FA00C2C6CCB6302`.
- Verified package contains `Ethify.exe` and `wintun.dll` beside it.
- Launch verification passed: rebuilt executable started and the local API responded at `127.0.0.1:18889`.
- UI verification confirmed the transfer views have no inline entry rows and the toolbar opens the URL and torrent dialogs.
- Taskbar shortcut updated to the rebuilt `D:\Ethifi\dist\Ethify-1.2.0-windows-x64\Ethify.exe`.

## Remaining environment limitation

`go test -race ./...` could not run because the Windows host initially had no CGO-capable C compiler. An attempt to install WinLibs via winget downloaded, but the download timed out with `0x80072ee2`. The normal test suite and all other verification commands passed.

## Manual checks for the morning

1. Open Ethify from the updated taskbar shortcut.
2. Confirm startup opens All Transfers.
3. Use **Add URL**, **Add Torrent**, Ctrl+U, and Ctrl+T; confirm the dialogs retain URL probing and `.torrent` browsing.
4. Confirm the download and torrent tables fill the space previously used by the inline entry rows.
5. Drag the sidebar splitter and collapse/expand Transfers, Categories, and Network.
6. Open Multi-WAN Router and confirm the Transfer Inspector is hidden and the router view fills the panel.
7. Without elevation, click Master Router. Confirm the inline administrator error and **Restart as Administrator** button appear.
8. Approve UAC, confirm Ethify relaunches elevated, and confirm Wintun activates with two or more IPv4 adapters.
9. Test HTTP 416/range fallback and stale URL refresh with one known resumable transfer.
10. Test torrent metadata restore, file selection, and queue persistence after closing/reopening.
