package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/alexpalyan/agent-office/internal/auth"
	"github.com/alexpalyan/agent-office/internal/config"
	"github.com/alexpalyan/agent-office/internal/install"
)

func execDoctorTest(rt config.Runtime, paths install.Paths, healthFn func(string, int) healthCheckResult, out *bytes.Buffer) {
	execDoctorWithClaude(rt, paths, healthFn, out,
		func(string) (string, error) { return "/fake/claude", nil },
		func(string, ...string) ([]byte, error) { return []byte("[]"), nil },
	)
}

func TestCheckClaudePluginReportsInstalledAndMissing(t *testing.T) {
	for _, tc := range []struct {
		name, output, want string
		lookErr            bool
		runErr             bool
	}{
		{name: "installed", output: `[{"id":"agent-office@agent-office","version":"1.2.3","enabled":true}]`, want: "installed (agent-office@agent-office v1.2.3)"},
		{name: "disabled", output: `[{"id":"agent-office@agent-office","version":"1.2.3","enabled":false}]`, want: "disabled (agent-office@agent-office v1.2.3)"},
		{name: "missing", output: `[]`, want: "not installed"},
		{name: "cli missing", want: "unknown (claude CLI not found)", lookErr: true},
		{name: "cli error", want: "check failed", runErr: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var out bytes.Buffer
			checkClaudePlugin(&out,
				func(string) (string, error) {
					if tc.lookErr {
						return "", os.ErrNotExist
					}
					return "/fake/claude", nil
				},
				func(string, ...string) ([]byte, error) {
					if tc.runErr {
						return []byte("permission denied"), os.ErrPermission
					}
					return []byte(tc.output), nil
				},
			)
			if !strings.Contains(out.String(), tc.want) {
				t.Fatalf("output = %q, want %q", out.String(), tc.want)
			}
		})
	}
}

func TestReportClaudeVersionCheckAlwaysReportsDryRunResult(t *testing.T) {
	for _, tc := range []struct {
		version string
		err     error
		want    string
	}{
		{version: "2.1.332", want: "supported"},
		{version: "2.1.100", err: os.ErrInvalid, want: "unsupported"},
		{err: os.ErrNotExist, want: "unavailable"},
	} {
		var out bytes.Buffer
		reportClaudeVersionCheck(&out, tc.version, tc.err)
		if !strings.Contains(out.String(), tc.want) || !strings.Contains(out.String(), install.MinClaudeCodeVersion) {
			t.Fatalf("report=%q, want status %q and minimum version", out.String(), tc.want)
		}
	}
}

func TestOpenOfficeInBrowserRedirectFile(t *testing.T) {
	home := t.TempDir()
	token := "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	redirectPath := filepath.Join(home, "open.html")

	// Plant a symlink at open.html to verify it is replaced, not written through.
	victim := filepath.Join(home, "victim.txt")
	if err := os.WriteFile(victim, []byte("untouched"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(victim, redirectPath); err != nil {
		t.Fatal(err)
	}

	var opened []string
	openOfficeInBrowser(home, "http://127.0.0.1:3334/", token, func(u string) {
		opened = append(opened, u)
	})

	if len(opened) != 1 {
		t.Fatalf("expected 1 open call, got %d", len(opened))
	}
	if strings.Contains(opened[0], token) {
		t.Fatalf("open argument leaked token: %s", opened[0])
	}
	if !strings.HasPrefix(opened[0], "file://") || !strings.HasSuffix(opened[0], "/open.html") {
		t.Fatalf("unexpected open URL: %s", opened[0])
	}

	// Verify symlink target was NOT modified.
	victimData, err := os.ReadFile(victim)
	if err != nil || string(victimData) != "untouched" {
		t.Fatalf("symlink target was overwritten! got=%q err=%v", string(victimData), err)
	}

	// Verify open.html is a regular 0600 file containing the redirect link.
	info, err := os.Lstat(redirectPath)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode()&os.ModeSymlink != 0 {
		t.Fatalf("open.html is still a symlink")
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("open.html perm = %o, want 0600", info.Mode().Perm())
	}
	content, err := os.ReadFile(redirectPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(content), "http://127.0.0.1:3334/#token="+token) {
		t.Fatalf("redirect file missing token URL: %s", content)
	}

	// Fallback when redirect file cannot be written: opens bare URL without token.
	var fallback []string
	badHome := filepath.Join(home, "missing", "nested")
	// Make "missing" a regular file so Mkdir/OpenFile fails.
	if err := os.WriteFile(filepath.Join(home, "missing"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	openOfficeInBrowser(badHome, "http://127.0.0.1:3334/", token, func(u string) {
		fallback = append(fallback, u)
	})
	if len(fallback) != 1 || fallback[0] != "http://127.0.0.1:3334/" {
		t.Fatalf("unexpected fallback open URL: %+v", fallback)
	}
}

func TestStopRefusesUnprovenAndDoctorNeverPrintsToken(t *testing.T) {
	home := t.TempDir()
	toks, err := auth.LoadOrInit(home)
	if err != nil {
		t.Fatal(err)
	}
	_ = auth.WriteSecretFile(filepath.Join(home, "server.pid"), "99999\n")

	// Unproven server on port -> must NOT kill PID.
	killed := 0
	var outBuf, errBuf bytes.Buffer
	code := execStop(home, 3334, func(string, int) healthCheckResult {
		return healthCheckResult{Reachable: true, Proven: false}
	}, func(pid int, sig syscall.Signal) error {
		killed = pid
		return nil
	}, &outBuf, &errBuf)
	if code == 0 || killed != 0 {
		t.Fatalf("expected stop to refuse unproven server, code=%d killed=%d", code, killed)
	}

	// Proven server -> sends SIGTERM to PID.
	code = execStop(home, 3334, func(string, int) healthCheckResult {
		return healthCheckResult{Reachable: true, Proven: true}
	}, func(pid int, sig syscall.Signal) error {
		killed = pid
		return nil
	}, &outBuf, &errBuf)
	if code != 0 || killed != 99999 {
		t.Fatalf("expected stop to kill 99999, code=%d killed=%d", code, killed)
	}

	// Doctor never prints the token.
	var docOut bytes.Buffer
	execDoctorTest(
		config.Runtime{HomeDir: home, Port: 3334},
		install.Paths{HomeDir: home, OfficeHome: home},
		func(string, int) healthCheckResult { return healthCheckResult{} },
		&docOut,
	)
	if strings.Contains(docOut.String(), toks.OfficeToken) {
		t.Fatalf("doctor leaked OfficeToken in output!")
	}
}

func TestDoctorChecksBinaryAndCodexWarning(t *testing.T) {
	home := t.TempDir()
	_, _ = auth.LoadOrInit(home)
	pathDir := t.TempDir()
	pathBin := filepath.Join(pathDir, "agent-office")
	if err := os.WriteFile(pathBin, []byte("#!/bin/sh\necho ok\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", pathDir)

	codexHooks := filepath.Join(home, "codex-hooks.json")
	claudeHooks := filepath.Join(home, "claude-settings.json")
	paths := install.Paths{
		HomeDir:        home,
		OfficeHome:     home,
		CodexHooks:     codexHooks,
		ClaudeSettings: claudeHooks,
		AgyHooks:       filepath.Join(home, "agy-hooks.json"),
		GeminiSettings: filepath.Join(home, "gemini-settings.json"),
	}
	if _, err := install.InstallTool("codex", paths, install.Options{BinPath: pathBin}); err != nil {
		t.Fatal(err)
	}
	// Claude points to a missing binary path.
	if _, err := install.InstallClaude(paths, install.Options{BinPath: filepath.Join(home, "missing-dir", "agent-office")}); err != nil {
		t.Fatal(err)
	}

	// 1. Hooks on PATH file without copy -> ok, no Stable: line.
	var docOut bytes.Buffer
	execDoctorTest(
		config.Runtime{HomeDir: home, Port: 3334},
		paths,
		func(string, int) healthCheckResult { return healthCheckResult{} },
		&docOut,
	)
	out := docOut.String()
	if strings.Contains(out, "Stable:") {
		t.Fatalf("doctor must not print Stable: line anymore:\n%s", out)
	}
	if !strings.Contains(out, "Hooks [codex]: ok") || !strings.Contains(out, "/hooks (trusted_hash)") {
		t.Fatalf("expected codex ok and /hooks warning in doctor output:\n%s", out)
	}
	if !strings.Contains(out, "Hooks [claude]: binary missing or not executable") {
		t.Fatalf("expected missing binary warning for claude in doctor output:\n%s", out)
	}

	// 2. Old unused copy exists at $AGENT_OFFICE_HOME/bin/agent-office while hooks use PATH -> warns unused copy.
	oldCopy, _, err := install.InstallBinary(pathBin, home)
	if err != nil {
		t.Fatal(err)
	}
	var docOut2 bytes.Buffer
	execDoctorTest(
		config.Runtime{HomeDir: home, Port: 3334},
		paths,
		func(string, int) healthCheckResult { return healthCheckResult{} },
		&docOut2,
	)
	if !strings.Contains(docOut2.String(), "unused copy at "+oldCopy) {
		t.Fatalf("expected unused copy notice in doctor output:\n%s", docOut2.String())
	}

	// 2b. Companion plist in HomeDir references oldCopy -> doctor must NOT say "safe to remove".
	if _, err := install.InstallCompanionLaunchAgent(home, oldCopy, home, false); err != nil {
		t.Fatal(err)
	}
	var docOut2b bytes.Buffer
	execDoctorTest(
		config.Runtime{HomeDir: home, Port: 3334},
		paths,
		func(string, int) healthCheckResult { return healthCheckResult{} },
		&docOut2b,
	)
	out2b := docOut2b.String()
	if strings.Contains(out2b, "safe to remove") || !strings.Contains(out2b, "used by companion LaunchAgent") {
		t.Fatalf("expected companion LaunchAgent notice without safe to remove:\n%s", out2b)
	}

	// 3. Hooks point to older copy while PATH has a newer binary -> suggests install-hooks.
	if _, err := install.InstallTool("codex", paths, install.Options{BinPath: oldCopy}); err != nil {
		t.Fatal(err)
	}
	future := time.Now().Add(10 * time.Second)
	if err := os.Chtimes(pathBin, future, future); err != nil {
		t.Fatal(err)
	}
	var docOut3 bytes.Buffer
	execDoctorTest(
		config.Runtime{HomeDir: home, Port: 3334},
		paths,
		func(string, int) healthCheckResult { return healthCheckResult{} },
		&docOut3,
	)
	if !strings.Contains(docOut3.String(), "newer agent-office in PATH") {
		t.Fatalf("expected newer PATH binary notice in doctor output:\n%s", docOut3.String())
	}
}

func TestParseJoinArgsMatchesPairOutput(t *testing.T) {
	// Exact form printed by `pair`: `agent-office join http://127.0.0.1:3334 --code <code`
	opts, err := parseJoinArgs([]string{"http://127.0.0.1:3334", "--code", "abcdef012345"})
	if err != nil || opts.URL != "http://127.0.0.1:3334" || opts.Code != "abcdef012345" || opts.NoLaunchAgent {
		t.Fatalf("positional URL before --code failed: (%+v, %v)", opts, err)
	}
	// Positional URL after --code with --no-launch-agent and --bin-path.
	opts, err = parseJoinArgs([]string{"--code", "abcdef012345", "--no-launch-agent", "--bin-path", "/usr/local/bin/agent-office", "http://127.0.0.1:3334"})
	if err != nil || opts.URL != "http://127.0.0.1:3334" || opts.Code != "abcdef012345" || !opts.NoLaunchAgent || opts.BinPathFlag != "/usr/local/bin/agent-office" {
		t.Fatalf("positional URL after --code failed: (%+v, %v)", opts, err)
	}
	// Explicit --url, --code=, and --copy form.
	opts, err = parseJoinArgs([]string{"--url=http://localhost:3334", "--code=abcdef012345", "--copy"})
	if err != nil || opts.URL != "http://localhost:3334" || opts.Code != "abcdef012345" || !opts.ForceCopy {
		t.Fatalf("explicit flags failed: (%+v, %v)", opts, err)
	}
}
