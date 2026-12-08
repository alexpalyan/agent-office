# Agent Office

[![CI](https://github.com/alexpalyan/agent-office/actions/workflows/ci.yml/badge.svg?branch=main)](https://github.com/alexpalyan/agent-office/actions/workflows/ci.yml)

Agent Office is a local office view and hook server for Claude Code, Codex, Antigravity, and Gemini CLI. It turns their activity into an office scene with a live chat and status panels.

![Agent Office with simulated agents](docs/images/office.png)

## Install a release

Choose the archive matching your system and CPU: macOS (`darwin_arm64` for Apple silicon or `darwin_amd64` for Intel) or Linux (`linux_arm64` or `linux_amd64`). For example, to download a macOS Apple silicon release:

See the [latest release](https://github.com/alexpalyan/agent-office/releases/latest) for the current version and all available archives.

```sh
curl -LO https://github.com/alexpalyan/agent-office/releases/download/vX.Y.Z/agent-office_X.Y.Z_darwin_arm64.tar.gz
tar -xzf agent-office_X.Y.Z_darwin_arm64.tar.gz
./agent-office install-hooks
./agent-office start
```

Replace `X.Y.Z` with the release version. On macOS, downloading the archive with `curl` avoids the quarantine attribute added by browsers. If you downloaded it in a browser and Gatekeeper blocks it, remove that attribute with `xattr -d com.apple.quarantine ./agent-office`.

To optionally verify the downloaded archive against the published checksums and provenance:

```sh
curl -LO https://github.com/alexpalyan/agent-office/releases/download/vX.Y.Z/checksums.txt
grep -F 'agent-office_X.Y.Z_darwin_arm64.tar.gz' checksums.txt | shasum -a 256 -c
gh attestation verify agent-office_X.Y.Z_darwin_arm64.tar.gz --repo alexpalyan/agent-office
```

## Build from source

Requirements: Go 1.26 or later and Node.js 22 or later.

```sh
git clone https://github.com/alexpalyan/agent-office.git
cd agent-office
make build
./agent-office install-hooks
./agent-office start
```

`make build` installs the locked web dependencies and builds the web app and Go binary.

## Commands

```sh
./agent-office install-hooks
./agent-office start
./agent-office doctor
./agent-office uninstall-hooks
```

`install-hooks` registers hooks for Claude Code, Codex, Antigravity, and Gemini CLI. `start` launches the local office; `doctor` checks the setup. `uninstall-hooks` removes Agent Office hook entries and restores a matching backup when possible.

The Claude Code subagent meters use a plugin mod and require Claude Code **2.1.332 or newer**. `install-hooks` installs or updates the local Agent Office marketplace plugin and configures its binary path; run `install-hooks` again after updating Agent Office to update the mod. `uninstall-hooks` removes the plugin and its private marketplace. For older Claude Code versions, use Agent Office `v0.1.0`, which uses the legacy status-line integration.

Agent Office stores its data in `~/.agent-office` by default. It adds hook entries to `~/.claude/settings.json`, `~/.codex/hooks.json`, `~/.gemini/settings.json`, and `~/.gemini/config/hooks.json`. For Claude Code it also sets `statusLine` in `~/.claude/settings.json`; `uninstall-hooks` removes the Agent Office status line and restores the previous value when available. Before changing an existing config, it creates a neighboring `.agent-office.bak` backup. Keep that file if you may need to restore the previous config manually. `AGENT_OFFICE_HOME` can point the app data to another directory.

After a Codex update changes the hook definitions, Codex may show **Hooks need review** and ask you to trust the hooks again; this is expected. When the office's **Answer here** setting is enabled, Codex permission requests can wait for a decision in the office. Use **Answer in terminal** on a Codex permission card to hand the request back to Codex's terminal menu; if the office cannot be reached, the hook returns immediately and Codex handles the request in its terminal.

With Claude Code selected, `install-hooks --tool claude --status-line-only` installs the status line and mod without hooks. `install-hooks --tool claude --no-status-line` skips both. The installer migrates the previous `subagentStatusLine` setting and restores a saved user command when one exists.

Hooks use the `agent-office` executable on `PATH` when available. Otherwise, the installer copies it to `~/.agent-office/bin/agent-office`; `--copy` forces this copy, and `--bin-path <path>` selects an explicit executable without copying. `uninstall-hooks` leaves the binary in place so other registrations or services can continue using it.

## Privacy

The office, hook server, and data stay on your machine. Agent Office does not send agent activity or telemetry to an external service. The page can show the office, agent roster, statuses, and chat without a token; sensitive prompt, response, and command text is redacted. Permission controls and prompt delivery require a trusted token. The translation-report link opens a GitHub issue form only if you choose it.

## Development

```sh
make test
make build
cd web && npm run dev
```

The Vite dev server uses port 3333 and proxies office WebSocket traffic to `AGENT_OFFICE_PORT` (default `3334`). `make test` runs the Go tests; `npm test` in `web/` runs the web tests. Regenerate the dependency notice after changing dependencies or the production bundle inventory with `node scripts/generate-third-party-notices.mjs`.

To publish a release, push a version tag such as `git tag vX.Y.Z && git push origin vX.Y.Z`; CI runs the checks and publishes the GitHub Release.

## Credits

Agent Office is a Go port of [W17ant/Claude-Office](https://github.com/W17ant/Claude-Office), released under the MIT License. Thanks to **EooL**, **gilberth**, and **waguirre** for tool adapter mappings and research. See [NOTICE.md](NOTICE.md) and [THIRD_PARTY_NOTICES.md](THIRD_PARTY_NOTICES.md).

Not affiliated with Anthropic, OpenAI or Google; product names are trademarks of their owners.
