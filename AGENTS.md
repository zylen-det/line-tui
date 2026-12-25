# line-tui contributor guidance

## Project

A standalone Go terminal UI client for a personal LINE account. New sign-ins use
LEGY as a secondary Android device, which may sign out another session of that
kind. The backend source is derived from `kongesque/line-cli` and maintained in
this repository as a single project. This repository contains no Matrix connector
or homeserver integration.

## Build and checks

Requirements: Go 1.27.5. macOS needs CGO and Xcode Command Line Tools for Keychain.
Linux and Windows support `CGO_ENABLED=0`. No libolm or ffmpeg is required.

```sh
./build.sh
./bin/line-tui --version
go build ./...
go test -race ./...
go vet ./...
```

If `goimports` and `staticcheck` are installed:

```sh
goimports -local "github.com/zylen-det/line-tui" -w internal cmd/line-tui pkg
staticcheck ./...
```

See [docs/DEVELOPMENT.md](docs/DEVELOPMENT.md#test-suites) for test tiers, shared
fixtures, and platform integration requirements.

## Package layout

- `cmd/line-tui`: executable entrypoint, flags, signal handling, and storage selection.
- `internal/tui`: Bubble Tea TUI, layout, inline image rendering (Kitty/iTerm2/halfblocks), album grouping, and modals.
- `internal/backend`: adapter seam (`Service` / `LineService`) and local history store between the TUI and LINE core.
- `internal/session`: login, credential storage (`FileStore` default, opt-in `KeychainStore`), process locks, token refresh, saved keys, and persistent request sequences.
- `internal/messaging`: history/decryption, sends/replies, generic files, reactions, unsend, and peer/group key negotiation.
- `internal/events`: SSE, reconnect, deduplication, and revision checkpoints.
- `internal/fault`: structured error classification and redaction.
- `pkg/line`: LINE HTTP/Thrift APIs, OBS transfers, and event sync over LEGY.
- `pkg/thrift`: bounded compact-Thrift codec for LEGY.
- `pkg/e2ee`: Letter Sealing manager.
- `pkg/crypto.go` and `pkg/runner_go.go`: pure-Go Letter Sealing primitives and runtime for LEGY sessions.

## Behavior and validation

Prefer Letter Sealing whenever supported. When LINE explicitly reports no E2EE
support, sends proceed over HTTPS/TLS without encryption confirmation and report
non-E2EE status. Preserve explicit capability checks before plaintext fallback.
Missing or malformed keys and transport failures must not silently downgrade
encryption.
Only an explicit send may register a group key, and it needs complete membership.
Remote mutations are attempted once with a persisted request sequence; reads can
recover authentication and retry. Never add automatic mutation retries.

Ordinary tests use synthetic data and fake APIs. Linux native keyring integration
requires a disposable private D-Bus session; Windows DPAPI tests use temporary
files. Live LINE tests require explicit authorization for the recipient, content,
and actions. Do not print credentials, encrypted chunks, or raw server bodies.

Keep upstream copyright/license notices and protocol provenance. Consult the
repo-local LINE implementation skill when new behavior needs protocol evidence.
PLAN.md is local and Git-ignored.

## Testing

- Prefer e2e: tests prove the built thing works (real binary/app/user flows), not that functions match expectations.
- Delete tests whose scope duplicates e2e or each other.
- Unit tests only for what e2e cannot reasonably cover (pure algorithms, edge parsing); state why.
- Treat ad-hoc tests for minor UI/feature fixes as temporary: delete them once verified.
- Expect total LOC to shrink when refactoring tests.
