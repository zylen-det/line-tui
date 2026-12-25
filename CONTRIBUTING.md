# Contributing

Use [AGENTS.md](AGENTS.md) and [docs/DEVELOPMENT.md](docs/DEVELOPMENT.md) for
build commands, test tiers, and contributor rules.

## Before you submit

- Keep changes focused and explain the problem, resulting behavior, and any
  limitations.
- Run the relevant checks from `AGENTS.md` (`go build ./...`, `go vet`,
  `go test ./...`).
- Use synthetic fixtures and fake APIs for ordinary tests. Live LINE tests
  require explicit authorization for the recipient, content, and actions.
- For protocol changes, explain the supporting evidence and preserve source
  provenance and upstream notices.

## Issues and pull requests

For suspected vulnerabilities, follow [SECURITY.md](SECURITY.md).

Use [GitHub Issues](https://github.com/zylen-det/line-tui/issues) for bug reports
and feature requests. For bugs, include `line-tui --version`, your OS, and a
redacted error. Omit passwords, tokens, QR login values, private messages,
encrypted chunks, and raw server response bodies from reports and logs.
