package install

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func testPaths(t *testing.T) Paths {
	t.Helper()
	root := t.TempDir()
	return Paths{
		HomeDir:        root,
		OfficeHome:     filepath.Join(root, ".agent-office"),
		ClaudeSettings: filepath.Join(root, ".claude", "settings.json"),
		CodexHooks:     filepath.Join(root, ".codex", "hooks.json"),
		GeminiSettings: filepath.Join(root, ".gemini", "settings.json"),
		AgyHooks:       filepath.Join(root, ".gemini", "config", "hooks.json"),
		AgySettings:    filepath.Join(root, ".gemini", "antigravity-cli", "settings.json"),
	}
}

func TestClaudeInstallMigrateIdempotentAndUninstall(t *testing.T) {
	paths := testPaths(t)
	bin := filepath.Join(t.TempDir(), "my bin", "agent-office")

	// Pre-populate settings.json with foreign hook, legacy agent-tracker.sh, and custom statusLine.
	orig := `{
  "customKey": "keep-me",
  "hooks": {
    "PreToolUse": [
      {
        "matcher": "Bash",
        "hooks": [{"type": "command", "command": "/usr/local/bin/my-other-hook"}]
      },
      {
        "matcher": "",
        "hooks": [{"type": "command", "command": "bash /old/hooks/agent-tracker.sh"}]
      }
    ]
  },
  "statusLine": {"type": "command", "command": "my-custom-statusline"}
}
`
	if err := os.MkdirAll(filepath.Dir(paths.ClaudeSettings), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(paths.ClaudeSettings, []byte(orig), 0o600); err != nil {
		t.Fatal(err)
	}

	// Dry-run writes nothing.
	dry, err := InstallClaude(paths, Options{BinPath: bin, DryRun: true})
	if err != nil || !dry.Changed {
		t.Fatalf("dry-run failed: res=%+v err=%v", dry, err)
	}
	afterDry, _ := os.ReadFile(paths.ClaudeSettings)
	if string(afterDry) != orig {
		t.Fatalf("dry-run modified settings.json")
	}

	// Install migrates legacy hook, quotes path with spaces, and saves statusline-prev.
	res, err := InstallClaude(paths, Options{BinPath: bin})
	if err != nil || !res.Changed {
		t.Fatalf("InstallClaude failed: res=%+v err=%v", res, err)
	}
	data, _ := os.ReadFile(paths.ClaudeSettings)
	text := string(data)
	if strings.Contains(text, "agent-tracker.sh") {
		t.Fatalf("legacy agent-tracker.sh was not migrated: %s", text)
	}
	if strings.Contains(text, `"subagentStatusLine"`) {
		t.Fatalf("install must not write the deprecated subagentStatusLine setting: %s", text)
	}
	if !strings.Contains(text, "/usr/local/bin/my-other-hook") || !strings.Contains(text, "keep-me") {
		t.Fatalf("foreign hook/key was lost: %s", text)
	}
	if !strings.Contains(text, `\"`+bin+`\" hook claude`) {
		t.Fatalf("expected quoted binary path in settings.json, got: %s", text)
	}
	prevBytes, err := os.ReadFile(filepath.Join(paths.OfficeHome, "statusline-prev"))
	if err != nil || strings.TrimSpace(string(prevBytes)) != "my-custom-statusline" {
		t.Fatalf("statusline-prev mismatch: %q, err=%v", string(prevBytes), err)
	}

	// Backup exists.
	if _, err := os.Stat(paths.ClaudeSettings + BackupSuffix); err != nil {
		t.Fatalf("expected backup file: %v", err)
	}

	// Installing a second time is idempotent (no change).
	res2, err := InstallClaude(paths, Options{BinPath: bin})
	if err != nil || res2.Changed {
		t.Fatalf("expected second InstallClaude to be no-op, got res=%+v err=%v", res2, err)
	}

	// Uninstall restores original statusLine and removes our hooks.
	unres, err := UninstallClaude(paths, Options{BinPath: bin})
	if err != nil || !unres.Changed {
		t.Fatalf("UninstallClaude failed: res=%+v err=%v", unres, err)
	}
	restored, _ := os.ReadFile(paths.ClaudeSettings)
	if strings.Contains(string(restored), "agent-office") {
		t.Fatalf("agent-office still present after uninstall: %s", restored)
	}
	if !strings.Contains(string(restored), "my-custom-statusline") || !strings.Contains(string(restored), "/usr/local/bin/my-other-hook") {
		t.Fatalf("original statusLine/foreign hook not restored: %s", restored)
	}
}

func TestClaudeInstallRestoresLegacySubagentStatusLine(t *testing.T) {
	paths := testPaths(t)
	if err := os.MkdirAll(filepath.Dir(paths.ClaudeSettings), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(paths.OfficeHome, 0o700); err != nil {
		t.Fatal(err)
	}
	legacy := `{"subagentStatusLine":{"type":"command","command":"/old/agent-office status-line --subagents"}}`
	if err := os.WriteFile(paths.ClaudeSettings, []byte(legacy), 0o600); err != nil {
		t.Fatal(err)
	}
	prevPath := filepath.Join(paths.OfficeHome, "subagent-statusline-prev")
	if err := os.WriteFile(prevPath, []byte("my-custom-subagent-line\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := InstallClaude(paths, Options{BinPath: "/tmp/agent-office", StatusLineOnly: true}); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(paths.ClaudeSettings)
	if err != nil {
		t.Fatal(err)
	}
	text := string(data)
	if strings.Contains(text, "/old/agent-office") || !strings.Contains(text, "my-custom-subagent-line") {
		t.Fatalf("legacy command was not restored: %s", text)
	}
	if !strings.Contains(text, `"statusLine"`) || strings.Contains(text, `"hooks"`) {
		t.Fatalf("--status-line-only must set only the main status line and no hooks: %s", text)
	}
	if _, err := os.Stat(prevPath); !os.IsNotExist(err) {
		t.Fatalf("legacy backup was not removed: %v", err)
	}
}

func TestClaudeInstallRestoresOrphanedLegacyBackup(t *testing.T) {
	paths := testPaths(t)
	if err := os.MkdirAll(filepath.Dir(paths.ClaudeSettings), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(paths.OfficeHome, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(paths.ClaudeSettings, []byte(`{"user":"keep"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	prevPath := filepath.Join(paths.OfficeHome, "subagent-statusline-prev")
	if err := os.WriteFile(prevPath, []byte("custom-line"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := InstallClaude(paths, Options{BinPath: "/tmp/agent-office", NoStatusLine: true}); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(paths.ClaudeSettings)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "custom-line") || strings.Contains(string(data), `"statusLine": {`) {
		t.Fatalf("orphaned previous command was not restored without setting the new main status line: %s", data)
	}
	if _, err := os.Stat(prevPath); !os.IsNotExist(err) {
		t.Fatalf("orphaned backup was not removed: %v", err)
	}
}

func TestClaudeInstallRemovesEmptyOrphanedLegacyBackupOnNoop(t *testing.T) {
	paths := testPaths(t)
	if err := os.MkdirAll(filepath.Dir(paths.ClaudeSettings), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(paths.OfficeHome, 0o700); err != nil {
		t.Fatal(err)
	}
	original := `{"user":"keep"}`
	if err := os.WriteFile(paths.ClaudeSettings, []byte(original), 0o600); err != nil {
		t.Fatal(err)
	}
	prevPath := filepath.Join(paths.OfficeHome, "subagent-statusline-prev")
	if err := os.WriteFile(prevPath, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	res, err := InstallClaude(paths, Options{BinPath: "/tmp/agent-office", NoStatusLine: true, StatusLineOnly: true})
	if err != nil || !res.Changed {
		t.Fatalf("result=%+v err=%v", res, err)
	}
	data, err := os.ReadFile(paths.ClaudeSettings)
	if err != nil || strings.TrimSpace(string(data)) != original {
		t.Fatalf("settings changed: %q err=%v", data, err)
	}
	if _, err := os.Stat(prevPath); !os.IsNotExist(err) {
		t.Fatalf("empty backup remains: %v", err)
	}
}

func TestClaudeUninstallRestoresPreviousSubagentStatusLine(t *testing.T) {
	paths := testPaths(t)
	if err := os.MkdirAll(filepath.Dir(paths.ClaudeSettings), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(paths.OfficeHome, 0o700); err != nil {
		t.Fatal(err)
	}
	legacy := `{"subagentStatusLine":{"type":"command","command":"/old/agent-office status-line --subagents"}}`
	if err := os.WriteFile(paths.ClaudeSettings, []byte(legacy), 0o600); err != nil {
		t.Fatal(err)
	}
	prevPath := filepath.Join(paths.OfficeHome, "subagent-statusline-prev")
	if err := os.WriteFile(prevPath, []byte("custom-subagent-command"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := UninstallClaude(paths, Options{}); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(paths.ClaudeSettings)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "custom-subagent-command") || strings.Contains(string(data), "/old/agent-office") {
		t.Fatalf("legacy user command was not restored: %s", data)
	}
	if _, err := os.Stat(prevPath); !os.IsNotExist(err) {
		t.Fatalf("legacy backup was not removed: %v", err)
	}
}

func TestClaudeUninstallRemovesEmptyBackupWhenSettingsAreMissing(t *testing.T) {
	paths := testPaths(t)
	if err := os.MkdirAll(paths.OfficeHome, 0o700); err != nil {
		t.Fatal(err)
	}
	prevPath := filepath.Join(paths.OfficeHome, "subagent-statusline-prev")
	if err := os.WriteFile(prevPath, nil, 0o600); err != nil {
		t.Fatal(err)
	}

	res, err := UninstallClaude(paths, Options{})
	if err != nil {
		t.Fatalf("uninstall: %v", err)
	}
	if !res.Changed {
		t.Fatalf("expected stale backup cleanup to be reported: %+v", res)
	}
	if _, err := os.Stat(paths.ClaudeSettings); !os.IsNotExist(err) {
		t.Fatalf("settings.json should remain absent, stat error=%v", err)
	}
	if _, err := os.Stat(prevPath); !os.IsNotExist(err) {
		t.Fatalf("empty backup should be removed, stat error=%v", err)
	}
}

func TestToolsInstallUninstallAndSafety(t *testing.T) {
	for _, tool := range []string{"codex", "antigravity", "gemini"} {
		t.Run(tool, func(t *testing.T) {
			paths := testPaths(t)
			bin := filepath.Join(t.TempDir(), "agent-office")

			// Install on clean dir creates config.
			res, err := InstallTool(tool, paths, Options{BinPath: bin})
			if err != nil || !res.Changed {
				t.Fatalf("InstallTool(%s) failed: res=%+v err=%v", tool, res, err)
			}
			// Antigravity must NOT create answer-agy-permissions.
			if _, err := os.Stat(filepath.Join(paths.OfficeHome, "answer-agy-permissions")); !os.IsNotExist(err) {
				t.Fatalf("install must not create answer-agy-permissions")
			}

			// Second install is idempotent.
			res2, err := InstallTool(tool, paths, Options{BinPath: bin})
			if err != nil || res2.Changed {
				t.Fatalf("second InstallTool(%s) should be no-op, got %+v err=%v", tool, res2, err)
			}

			// Uninstall removes created file cleanly.
			unres, err := UninstallTool(tool, paths, Options{BinPath: bin})
			if err != nil || !unres.Changed {
				t.Fatalf("UninstallTool(%s) failed: %+v err=%v", tool, unres, err)
			}
			file, _ := TargetFile(tool, paths)
			if _, err := os.Stat(file); !os.IsNotExist(err) {
				t.Fatalf("expected %s to be removed on uninstall", file)
			}
		})
	}
}

func TestCodexPermissionRequestHookIsSynchronousAndMigrated(t *testing.T) {
	paths := testPaths(t)
	if err := os.MkdirAll(filepath.Dir(paths.CodexHooks), 0o755); err != nil {
		t.Fatal(err)
	}
	legacy := `{"hooks":{"PermissionRequest":[{"hooks":[{"type":"command","command":"/old/agent-office hook codex","timeout":2,"async":true}]}]}}`
	if err := os.WriteFile(paths.CodexHooks, []byte(legacy), 0o600); err != nil {
		t.Fatal(err)
	}

	res, err := InstallTool("codex", paths, Options{BinPath: filepath.Join(t.TempDir(), "agent-office")})
	if err != nil || !res.Changed {
		t.Fatalf("install should migrate stale Codex hook: result=%+v err=%v", res, err)
	}

	data, err := os.ReadFile(paths.CodexHooks)
	if err != nil {
		t.Fatal(err)
	}
	var config struct {
		Hooks map[string][]struct {
			Hooks []map[string]any `json:"hooks"`
		} `json:"hooks"`
	}
	if err := json.Unmarshal(data, &config); err != nil {
		t.Fatalf("decode installed hooks: %v", err)
	}
	assertCodexHook := func(event string, wantTimeout float64, wantAsync bool) {
		t.Helper()
		groups := config.Hooks[event]
		if len(groups) != 1 || len(groups[0].Hooks) != 1 {
			t.Fatalf("%s hook groups = %+v", event, groups)
		}
		hook := groups[0].Hooks[0]
		if got := hook["timeout"]; got != wantTimeout {
			t.Fatalf("%s timeout = %v, want %v", event, got, wantTimeout)
		}
		gotAsync, hasAsync := hook["async"].(bool)
		if wantAsync {
			if !hasAsync || gotAsync != wantAsync {
				t.Fatalf("%s async = %v (present=%v), want true", event, gotAsync, hasAsync)
			}
		} else if hasAsync {
			t.Fatalf("%s hook must omit async, got %v", event, gotAsync)
		}
	}
	assertCodexHook("PermissionRequest", 600, false)
	assertCodexHook("PreToolUse", 2, true)
}

func TestToolHookRenameMigration(t *testing.T) {
	for _, tool := range []string{"codex", "gemini", "antigravity"} {
		t.Run(tool, func(t *testing.T) {
			paths := testPaths(t)
			file, _ := TargetFile(tool, paths)
			if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
				t.Fatal(err)
			}
			oldBackup := file + ".claude-office.bak"
			if err := os.WriteFile(oldBackup, []byte("preserve me"), 0o600); err != nil {
				t.Fatal(err)
			}
			oldConfig := `{"hooks":{"SessionStart":[{"hooks":[{"type":"command","command":"/legacy/claude-office hook ` + tool + `"}]}]}}`
			if tool == "antigravity" {
				oldConfig = `{"claude-office":{"SessionStart":[{"type":"command","command":"/legacy/agent-office hook antigravity SessionStart"}]}}`
			}
			if err := os.WriteFile(file, []byte(oldConfig), 0o600); err != nil {
				t.Fatal(err)
			}
			bin := filepath.Join(t.TempDir(), "agent-office")
			if _, err := InstallTool(tool, paths, Options{BinPath: bin}); err != nil {
				t.Fatal(err)
			}
			installed, err := os.ReadFile(file)
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(string(installed), "claude-office") || !strings.Contains(string(installed), "agent-office") || strings.Contains(string(installed), "/legacy/") {
				t.Fatalf("old hooks not migrated cleanly: %s", installed)
			}
			if again, err := InstallTool(tool, paths, Options{BinPath: bin}); err != nil || again.Changed {
				t.Fatalf("repeat install must be a no-op: %+v %v", again, err)
			}
			if _, err := UninstallTool(tool, paths, Options{}); err != nil {
				t.Fatal(err)
			}
			remaining, err := os.ReadFile(file)
			if err != nil && !os.IsNotExist(err) {
				t.Fatal(err)
			}
			if strings.Contains(string(remaining), "agent-office") || strings.Contains(string(remaining), "claude-office") {
				t.Fatalf("old hooks remain after uninstall: %s", remaining)
			}
			backup, err := os.ReadFile(oldBackup)
			if err != nil || string(backup) != "preserve me" {
				t.Fatalf("old backup changed: %q, %v", backup, err)
			}
		})
	}
	t.Run("claude", func(t *testing.T) {
		paths := testPaths(t)
		if err := os.MkdirAll(filepath.Dir(paths.ClaudeSettings), 0o755); err != nil {
			t.Fatal(err)
		}
		oldBackup := paths.ClaudeSettings + ".claude-office.bak"
		if err := os.WriteFile(oldBackup, []byte("preserve me"), 0o600); err != nil {
			t.Fatal(err)
		}
		old := `{"hooks":{"SessionStart":[{"matcher":"","hooks":[{"type":"command","command":"/legacy/claude-office hook claude"}]}]}}`
		if err := os.WriteFile(paths.ClaudeSettings, []byte(old), 0o600); err != nil {
			t.Fatal(err)
		}
		bin := filepath.Join(t.TempDir(), "agent-office")
		if _, err := InstallClaude(paths, Options{BinPath: bin}); err != nil {
			t.Fatal(err)
		}
		installed, _ := os.ReadFile(paths.ClaudeSettings)
		if strings.Contains(string(installed), "/legacy/claude-office") || !strings.Contains(string(installed), bin) {
			t.Fatalf("Claude hooks not migrated: %s", installed)
		}
		if res, err := InstallClaude(paths, Options{BinPath: bin}); err != nil || res.Changed {
			t.Fatalf("repeat install must be a no-op: %+v %v", res, err)
		}
		if _, err := UninstallClaude(paths, Options{}); err != nil {
			t.Fatal(err)
		}
		remaining, _ := os.ReadFile(paths.ClaudeSettings)
		if strings.Contains(string(remaining), "hook claude") {
			t.Fatalf("Claude hook remains after uninstall: %s", remaining)
		}
		backup, err := os.ReadFile(oldBackup)
		if err != nil || string(backup) != "preserve me" {
			t.Fatalf("old backup changed: %q %v", backup, err)
		}
	})
}

func TestRefusesInvalidJSONAndSymlinks(t *testing.T) {
	paths := testPaths(t)
	bin := filepath.Join(t.TempDir(), "agent-office")

	// 1. Invalid JSON (with comments) -> error, untouched.
	_ = os.MkdirAll(filepath.Dir(paths.ClaudeSettings), 0o755)
	invalid := "// comment\n{}"
	_ = os.WriteFile(paths.ClaudeSettings, []byte(invalid), 0o600)
	if _, err := InstallClaude(paths, Options{BinPath: bin}); err == nil {
		t.Fatalf("expected error on JSON with comments")
	}
	got, _ := os.ReadFile(paths.ClaudeSettings)
	if string(got) != invalid {
		t.Fatalf("invalid JSON file was modified")
	}

	// 2. Symlink -> error, target untouched.
	_ = os.MkdirAll(filepath.Dir(paths.CodexHooks), 0o755)
	target := filepath.Join(t.TempDir(), "real.json")
	_ = os.WriteFile(target, []byte("{}"), 0o600)
	_ = os.Symlink(target, paths.CodexHooks)
	if _, err := InstallTool("codex", paths, Options{BinPath: bin}); err == nil {
		t.Fatalf("expected error on symlinked config file")
	}
}

func TestOrderedJSONPreservesOrderNumbersAndExternalEdits(t *testing.T) {
	paths := testPaths(t)
	bin := "/usr/local/bin/agent-office"
	_ = os.MkdirAll(filepath.Dir(paths.ClaudeSettings), 0o755)

	initial := `{
  "z_first": 12345678901234567890,
  "a_second": {
    "float": 1.0,
    "sci": 1e5,
    "secret": "foreign-value-should-not-appear-in-dry-run"
  },
  "permissions": {
    "allow": [
      "Read"
    ]
  },
  "hooks": {
    "Stop": [
      {
        "hooks": [
          {
            "type": "command",
            "command": "echo foreign-stop"
          }
        ]
      }
    ],
    "CustomEvent": [
      {
        "hooks": [
          {
            "type": "command",
            "command": "echo custom"
          }
        ]
      }
    ],
    "PreToolUse": [
      {
        "matcher": "Bash",
        "hooks": [
          {
            "type": "command",
            "command": "echo foreign-pre"
          }
        ]
      }
    ]
  },
  "m_last": true
}
`
	if err := os.WriteFile(paths.ClaudeSettings, []byte(initial), 0o600); err != nil {
		t.Fatal(err)
	}

	// 1. Dry-run: must report specific changes without foreign values and without modifying file.
	dryRes, err := InstallClaude(paths, Options{BinPath: bin, DryRun: true})
	if err != nil {
		t.Fatalf("InstallClaude dry-run: %v", err)
	}
	if !dryRes.Changed || len(dryRes.Changes) == 0 {
		t.Fatalf("expected non-empty dry-run changes, got %+v", dryRes)
	}
	joined := strings.Join(dryRes.Changes, "\n")
	if strings.Contains(joined, "foreign-value-should-not-appear-in-dry-run") || strings.Contains(joined, "echo foreign-stop") {
		t.Fatalf("dry-run output leaked foreign values:\n%s", joined)
	}
	if !strings.Contains(joined, "add hook Stop") || !strings.Contains(joined, "set statusLine") {
		t.Fatalf("expected add hook Stop and set statusLine in dry-run changes:\n%s", joined)
	}
	afterDry, _ := os.ReadFile(paths.ClaudeSettings)
	if string(afterDry) != initial {
		t.Fatalf("dry-run modified file on disk")
	}

	// 2. Real install: preserves top-level key order, hooks event order, and exact number literals.
	if _, err := InstallClaude(paths, Options{BinPath: bin}); err != nil {
		t.Fatalf("InstallClaude: %v", err)
	}
	installedBytes, _ := os.ReadFile(paths.ClaudeSettings)
	installed := string(installedBytes)

	topOrder := []string{`"z_first": 12345678901234567890`, `"a_second":`, `"permissions":`, `"hooks":`, `"m_last": true`, `"statusLine":`}
	prev := -1
	for _, needle := range topOrder {
		idx := strings.Index(installed, needle)
		if idx <= prev {
			t.Fatalf("top-level key order or number literal broken for %q (idx=%d prev=%d)\n%s", needle, idx, prev, installed)
		}
		prev = idx
	}
	for _, numNeedle := range []string{`"float": 1.0`, `"sci": 1e5`} {
		if !strings.Contains(installed, numNeedle) {
			t.Fatalf("number literal %q not preserved:\n%s", numNeedle, installed)
		}
	}

	hooksStart := strings.Index(installed, `"hooks":`)
	hooksSection := installed[hooksStart:]
	eventOrder := []string{`"Stop":`, `"CustomEvent":`, `"PreToolUse":`, `"SessionStart":`}
	prev = -1
	for _, ev := range eventOrder {
		idx := strings.Index(hooksSection, ev)
		if idx <= prev {
			t.Fatalf("hooks event order broken for %q (idx=%d prev=%d)\n%s", ev, idx, prev, hooksSection)
		}
		prev = idx
	}

	// 3. External edit inside permissions -> uninstall yields initial + only that external edit.
	edited := strings.Replace(installed, `"allow": [`, `"deny": [`+"\n      \"Write\"\n    ],\n    \"allow\": [", 1)
	if edited == installed {
		t.Fatalf("failed to apply external edit")
	}
	if err := os.WriteFile(paths.ClaudeSettings, []byte(edited), 0o600); err != nil {
		t.Fatal(err)
	}

	unRes, err := UninstallClaude(paths, Options{BinPath: bin})
	if err != nil {
		t.Fatalf("UninstallClaude: %v", err)
	}
	if !unRes.Changed || len(unRes.Changes) == 0 {
		t.Fatalf("expected uninstall changes, got %+v", unRes)
	}
	finalBytes, _ := os.ReadFile(paths.ClaudeSettings)
	expectedFinal := strings.Replace(initial, `"allow": [`, `"deny": [`+"\n      \"Write\"\n    ],\n    \"allow\": [", 1)
	if string(finalBytes) != expectedFinal {
		t.Fatalf("round-trip mismatch:\ngot:\n%s\nwant:\n%s", string(finalBytes), expectedFinal)
	}
}

func TestInstallBinaryAndExtractHookBinaries(t *testing.T) {
	home := t.TempDir()
	srcDir := t.TempDir()
	srcBin := filepath.Join(srcDir, "agent-office")
	if err := os.WriteFile(srcBin, []byte("#!/bin/sh\necho ok\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	dst, copied, err := InstallBinary(srcBin, home)
	if err != nil {
		t.Fatalf("InstallBinary: %v", err)
	}
	if !copied || dst != InstalledBinPath(home) {
		t.Fatalf("unexpected InstallBinary result: dst=%q copied=%v", dst, copied)
	}
	st, err := os.Stat(dst)
	if err != nil || st.Mode().Perm() != 0o755 {
		t.Fatalf("installed binary stat = (%v, %v), want 0755", st, err)
	}

	// Idempotent second copy -> copied=false.
	_, copied2, err := InstallBinary(srcBin, home)
	if err != nil || copied2 {
		t.Fatalf("expected idempotent InstallBinary (copied=false), got copied=%v err=%v", copied2, err)
	}
	// Copying from dst to itself -> copied=false.
	_, copiedSelf, err := InstallBinary(dst, home)
	if err != nil || copiedSelf {
		t.Fatalf("expected self-copy to be no-op, got copied=%v err=%v", copiedSelf, err)
	}

	// ExtractHookBinaries finds unique binary paths from hooks and statusLine.
	cfg := []byte(`{
		"hooks": {"Stop": [{"hooks": [{"type": "command", "command": "` + dst + ` hook codex Stop"}]}]},
		"statusLine": {"type": "command", "command": "` + dst + ` status-line"}
	}`)
	gotBins := ExtractHookBinaries(cfg)
	if len(gotBins) != 1 || gotBins[0] != dst {
		t.Fatalf("ExtractHookBinaries = %v, want [%s]", gotBins, dst)
	}
}

func TestCompanionLaunchAgentInstallAndUninstall(t *testing.T) {
	userHome := t.TempDir()
	officeHome := t.TempDir()
	binPath := filepath.Join(officeHome, "bin", "agent-office")

	plistPath, err := InstallCompanionLaunchAgent(userHome, binPath, officeHome, false)
	if err != nil {
		t.Fatalf("InstallCompanionLaunchAgent: %v", err)
	}
	raw, err := os.ReadFile(plistPath)
	if err != nil {
		t.Fatalf("ReadFile(%s): %v", plistPath, err)
	}
	s := string(raw)
	for _, want := range []string{CompanionLaunchAgentLabel, binPath, "<string>companion</string>", "<key>KeepAlive</key>", "<true/>", officeHome} {
		if !strings.Contains(s, want) {
			t.Fatalf("plist missing %q:\n%s", want, s)
		}
	}

	removed, err := UninstallCompanionLaunchAgent(userHome, false)
	if err != nil || !removed {
		t.Fatalf("UninstallCompanionLaunchAgent = (%v, %v), want (true, nil)", removed, err)
	}
	if _, err := os.Stat(plistPath); !os.IsNotExist(err) {
		t.Fatalf("expected plist to be removed")
	}
}

func TestResolveHookBinaryAndLaunchAgentParity(t *testing.T) {
	officeHome := t.TempDir()
	exeDir := t.TempDir()
	exePath := filepath.Join(exeDir, "real-agent-office")
	if err := os.WriteFile(exePath, []byte("#!/bin/sh\necho ok\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	gotPath, reason, needCopy, err := ResolveHookBinary(ResolveBinaryOptions{
		OfficeHome: officeHome,
		ExePath:    exePath,
		LookPath:   func(string) (string, error) { return exePath, nil }, // will be rejected if under TempDir
	})
	if err != nil || !needCopy {
		t.Fatalf("expected TempDir PATH binary to fall back to copy, got (%q, %q, %v, %v)", gotPath, reason, needCopy, err)
	}

	// t.TempDir() lives under os.TempDir(), which the ephemeral-path guard rejects.
	// Point TMPDIR elsewhere so later t.TempDir() dirs count as non-temporary PATH entries.
	fakeTmp := t.TempDir()
	t.Setenv("TMPDIR", fakeTmp)

	pathDir := t.TempDir()
	// Ensure pathDir is not under fakeTmp (it's under /var/folders/..., while TMPDIR is fakeTmp).
	pathLink := filepath.Join(pathDir, "agent-office")
	if err := os.Symlink(exePath, pathLink); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", pathDir)

	// 1 & 2. Real exec.LookPath finds symlink in PATH -> returns symlink path verbatim (not exePath), needCopy=false!
	gotPath, reason, needCopy, err = ResolveHookBinary(ResolveBinaryOptions{
		OfficeHome: officeHome,
		ExePath:    exePath,
	})
	if err != nil || needCopy || gotPath != pathLink || reason != "found in PATH" {
		t.Fatalf("PATH symlink resolve = (%q, %q, %v, %v), want (%q, found in PATH, false, nil)", gotPath, reason, needCopy, err, pathLink)
	}

	// Join LaunchAgent plist gets the exact same resolved symlink path.
	plist := string(RenderCompanionPlist(gotPath, officeHome))
	if !strings.Contains(plist, "<string>"+pathLink+"</string>") {
		t.Fatalf("LaunchAgent plist did not use resolved PATH symlink %q:\n%s", pathLink, plist)
	}

	// 3. Another file named agent-office in PATH (not SameFile) -> falls back to copy (needCopy=true).
	otherDir := t.TempDir()
	otherBin := filepath.Join(otherDir, "agent-office")
	if err := os.WriteFile(otherBin, []byte("#!/bin/sh\necho other\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", otherDir)
	gotPath, reason, needCopy, err = ResolveHookBinary(ResolveBinaryOptions{
		OfficeHome: officeHome,
		ExePath:    exePath,
	})
	if err != nil || !needCopy || gotPath != InstalledBinPath(officeHome) || reason != "not in PATH" {
		t.Fatalf("different file in PATH = (%q, %q, %v, %v), want copy fallback", gotPath, reason, needCopy, err)
	}

	// 4. Not in PATH -> falls back to copy (needCopy=true).
	t.Setenv("PATH", t.TempDir())
	gotPath, reason, needCopy, err = ResolveHookBinary(ResolveBinaryOptions{
		OfficeHome: officeHome,
		ExePath:    exePath,
	})
	if err != nil || !needCopy || gotPath != InstalledBinPath(officeHome) {
		t.Fatalf("not in PATH = (%q, %q, %v, %v), want copy fallback", gotPath, reason, needCopy, err)
	}

	// 5. --copy forces copy even when binary is in PATH.
	t.Setenv("PATH", pathDir)
	gotPath, reason, needCopy, err = ResolveHookBinary(ResolveBinaryOptions{
		ForceCopy:  true,
		OfficeHome: officeHome,
		ExePath:    exePath,
	})
	if err != nil || !needCopy || gotPath != InstalledBinPath(officeHome) || reason != "--copy" {
		t.Fatalf("--copy = (%q, %q, %v, %v)", gotPath, reason, needCopy, err)
	}

	// 6. --bin-path with existing executable -> uses it without copy; with missing file -> error.
	gotPath, reason, needCopy, err = ResolveHookBinary(ResolveBinaryOptions{
		BinPathFlag: pathLink,
		OfficeHome:  officeHome,
		ExePath:     exePath,
	})
	if err != nil || needCopy || gotPath != pathLink || reason != "--bin-path" {
		t.Fatalf("--bin-path existing = (%q, %q, %v, %v)", gotPath, reason, needCopy, err)
	}
	if _, _, _, err := ResolveHookBinary(ResolveBinaryOptions{
		BinPathFlag: filepath.Join(t.TempDir(), "missing-bin"),
		OfficeHome:  officeHome,
		ExePath:     exePath,
	}); err == nil {
		t.Fatalf("expected error for missing --bin-path")
	}
}

func TestAntigravityStatusLinePreservesAndRestoresCustomCommand(t *testing.T) {
	paths := testPaths(t)
	if err := os.MkdirAll(filepath.Dir(paths.AgySettings), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(paths.AgySettings, []byte(`{"theme":"dark","statusLine":{"type":"command","command":"my-status"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	res, err := InstallAgyStatusLine(paths, "/tmp/agent-office", false)
	if err != nil {
		t.Fatal(err)
	}
	if !res.Changed {
		t.Fatal("expected settings to change")
	}
	data, err := os.ReadFile(paths.AgySettings)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), `"stack_with_default": true`) || !strings.Contains(string(data), `status-line --agent antigravity`) {
		t.Fatalf("status line not installed: %s", data)
	}
	prev, err := os.ReadFile(filepath.Join(paths.OfficeHome, "statusline-prev-antigravity"))
	if err != nil || strings.TrimSpace(string(prev)) != "my-status" {
		t.Fatalf("custom command not backed up: %q %v", prev, err)
	}
	if _, err := UninstallAgyStatusLine(paths, false); err != nil {
		t.Fatal(err)
	}
	data, err = os.ReadFile(paths.AgySettings)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), `"command": "my-status"`) || strings.Contains(string(data), `stack_with_default`) {
		t.Fatalf("custom status line not restored: %s", data)
	}
}
