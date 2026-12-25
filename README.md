<p align="center">
  <img src="assets/line-tui-logo.svg" alt="line-tui logo" width="160">
</p>

# line-tui

Terminal UI client for a personal LINE account, built in pure Go.

![line-tui screenshot](assets/line-tui-screenshot.png)

## Features

- **LEGY transport & local history**: Signs in as a secondary Android device over LINE's LEGY protocol (your phone stays signed in). As a secondary device, LINE's servers only expose recent history (roughly the past 14 days), while any messages viewed or received in `line-tui` are saved locally so your history stays available across restarts.
- **Letter Sealing E2EE**: End-to-end encryption for messages and files when supported by the chat, with explicit capability checks before HTTPS/TLS fallback.
- **Inline image preview**: Automatic terminal graphics protocol detection (`Kitty` -> `iTerm2` -> `halfblocks`), configurable via `LINE_TUI_IMAGE_PROTOCOL` (`auto`, `kitty`, `iterm2`, `halfblocks`) and `LINE_TUI_IMAGE_QUALITY` (`efficient`, `balanced`, `high`, `original`).
- **Album row grouping & large viewer**: Groups consecutive image messages into album rows and opens a large image viewer modal on `o`.
- **QR and email login**: Supports QR code login and email/password login from the terminal UI.

## Install

Install the latest prebuilt binary from [GitHub Releases](https://github.com/zylen-det/line-tui/releases):

```sh
curl -fsSL https://github.com/zylen-det/line-tui/releases/latest/download/install.sh | sh
```

Or download a prebuilt binary directly (`linux-amd64`, `linux-arm64`, `darwin-amd64`, `darwin-arm64`, `windows-amd64.exe`) from the release page.

## Build and run

Requirements: Go 1.27.5. Linux and Windows support `CGO_ENABLED=0`; macOS requires CGO and Xcode Command Line Tools when using Keychain.

```sh
./build.sh
./bin/line-tui --version
./bin/line-tui
```

Or build and run directly with Go:

```sh
go build -o bin/line-tui ./cmd/line-tui
./bin/line-tui
```

To install into `~/.local/bin` (or a custom directory):

```sh
./install.sh
```

### Flags and environment variables

```text
--version           Print version and exit
--storage string    Session storage backend: file (default) or keychain
```

Environment variables:

- `LINE_TUI_STATE`: Override the default session file path.
- `LINE_TUI_IMAGE_PROTOCOL`: `auto` (default), `kitty`, `iterm2`, or `halfblocks`.
- `LINE_TUI_IMAGE_QUALITY`: `efficient`, `balanced` (default), `high`, or `original`.

## Login and session storage

By default (`--storage=file`), `line-tui` persists session state in a private `0600` JSON file inside a `0700` directory without contacting D-Bus, Secret Service, or systemd:

- `$LINE_TUI_STATE` if set
- otherwise `$XDG_STATE_HOME/line-tui/session.json`
- otherwise `~/.local/state/line-tui/session.json`

OS keychain storage is opt-in via `--storage=keychain`. There is no silent fallback between storage backends.

## Attribution and license

`line-tui` is licensed under the [MIT License](LICENSE).
The LINE protocol, session, messaging, and Letter Sealing backend source is derived from [`kongesque/line-cli`](https://github.com/kongesque/line-cli) under the MIT License.
