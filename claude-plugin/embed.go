// Package claudeplugin contains the Claude Code mod assets embedded for install.
package claudeplugin

import "embed"

// Files contains the files needed to install and run the Agent Office mod.
//
//go:embed .claude-plugin/plugin.json .claude-plugin/marketplace.json hooks/hooks.json hooks/register.ts
var Files embed.FS
