# Contributing to Splixo

Splixo is a local desktop application for download management, adapter
selection, and optional local traffic routing. Contributions should preserve
the distinction between independent flows and single-connection bandwidth:
the application has no relay server or remote tunnel.

## Development

Use the repository's Go and UI toolchains. The core checks are:

```sh
go test ./... -timeout 120s
go build ./...
npm --prefix ui_source run build
```

Run focused package tests while iterating, then the full checks for changes
that affect shared behavior. Do not claim a platform-specific runtime check
unless it was actually run on that platform.

## Game profile data

Game catalog entries are dashboard metadata. Process names and region labels
can help users identify a game, but profile CIDRs do not install routes or
redirect game traffic. Keep entries factual and avoid implying that a
particular game, launcher, anti-cheat, or ISP will work with a feature unless
that behavior has been verified.

When changing profile parsing or the bundled catalog, add or update focused
tests in `pkg/profiles`. Preserve compatibility with older saved profile
documents that may contain unknown fields.

## Networking invariants

- Bind each outbound connection to the requested adapter; do not silently
  fall back to another adapter when binding fails.
- Split HTTP downloads only when range support and per-adapter reachability
  are established. Preserve pause, cancellation, resume, and cleanup behavior.
- Keep system-wide routing opt-in, report elevation and route errors clearly,
  and preserve rollback/disable cleanup.
- Preserve IPv6 fail-closed behavior where the local backend cannot safely
  forward IPv6.
- Do not add a relay server, remote tunnel, or server-side session feature.

## Pull requests

- Keep changes focused and include regression tests for changed behavior.
- Run relevant tests, build, and UI type/build checks; include exact outcomes.
- Do not include credentials, user configuration, or real download data.
- Use clear commit messages and update directly related documentation.

Splixo is independent and is not affiliated with the game publishers whose
names may appear in its profile catalog. See the [disclaimer](docs/DISCLAIMER.md).
