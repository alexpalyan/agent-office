# Changelog

## Unreleased

- Replace Claude Code's deprecated `subagentStatusLine` integration with a local plugin mod. Installation requires Claude Code 2.1.332 or newer; older versions can use Agent Office v0.1.0.
- `install-hooks` now installs or updates the embedded Claude Code mod, migrates the previous subagent status-line setting, and removes the mod during `uninstall-hooks`.
