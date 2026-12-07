package install

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
)

func TestClaudeVersionParsingAndComparison(t *testing.T) {
	for _, tc := range []struct {
		input string
		want  string
	}{
		{"2.1.332 (Claude Code)", "2.1.332"},
		{"Claude Code 2.1.10", "2.1.10"},
		{"v2.1.9+build.4", "2.1.9"},
	} {
		got, err := ExtractClaudeVersion(tc.input)
		if err != nil || got != tc.want {
			t.Errorf("ExtractClaudeVersion(%q) = %q, %v; want %q", tc.input, got, err, tc.want)
		}
	}
	for _, tc := range []struct {
		a, b string
		want int
	}{
		{"2.1.9", "2.1.10", -1},
		{"2.1.332", MinClaudeCodeVersion, 0},
		{"2.2.0", MinClaudeCodeVersion, 1},
	} {
		got, err := CompareVersions(tc.a, tc.b)
		if err != nil || got != tc.want {
			t.Errorf("CompareVersions(%q, %q) = %d, %v; want %d", tc.a, tc.b, got, err, tc.want)
		}
	}
}

func TestCheckClaudeVersion(t *testing.T) {
	for _, tc := range []struct {
		name    string
		path    string
		output  string
		runErr  error
		wantErr string
	}{
		{name: "current", path: "/claude", output: "2.1.332 (Claude Code)"},
		{name: "older", path: "/claude", output: "2.1.9", wantErr: "too old"},
		{name: "missing", wantErr: "was not found"},
		{name: "command failed", path: "/claude", runErr: errors.New("not executable"), wantErr: "--version"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			got, err := CheckClaudeVersion(tc.path, func(name string, args ...string) ([]byte, error) {
				calls++
				if name != tc.path || strings.Join(args, " ") != "--version" {
					t.Fatalf("unexpected command: %s %v", name, args)
				}
				return []byte(tc.output), tc.runErr
			})
			if tc.wantErr == "" && err != nil {
				t.Fatal(err)
			}
			if tc.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tc.wantErr)) {
				t.Fatalf("error = %v, want substring %q", err, tc.wantErr)
			}
			if tc.name == "missing" && calls != 0 {
				t.Fatalf("missing CLI ran %d commands", calls)
			}
			if tc.name == "current" && got != MinClaudeCodeVersion {
				t.Fatalf("got version %q", got)
			}
		})
	}
}

func TestInstallClaudeModUsesMarketplaceConfigAndUpdates(t *testing.T) {
	home := t.TempDir()
	assets := testClaudeModAssets()
	var calls [][]string
	run := func(name string, args ...string) ([]byte, error) {
		calls = append(calls, append([]string{name}, args...))
		return []byte(`{"outcome":"ok"}`), nil
	}
	changes, err := InstallClaudeMod(home, filepath.Join(home, ".claude", "settings.json"), "/claude", "/path/to/agent-office", "1.2.3", assets, false, run)
	if err != nil {
		t.Fatal(err)
	}
	if len(changes) == 0 || len(calls) != 2 {
		t.Fatalf("changes=%v calls=%v", changes, calls)
	}
	pluginPath := filepath.Join(home, ClaudePluginDirName, ".claude-plugin", "plugin.json")
	pluginJSON, err := os.ReadFile(pluginPath)
	if err != nil || !strings.Contains(string(pluginJSON), `"version": "1.2.3"`) {
		t.Fatalf("plugin version was not set: %s (%v)", pluginJSON, err)
	}
	marketplacePath, _ := filepath.Abs(filepath.Join(home, ClaudePluginDirName))
	if strings.Join(calls[0], " ") != "/claude plugin install agent-office --marketplace "+marketplacePath+" --config binPath=/path/to/agent-office --scope user --json -y" {
		t.Fatalf("unexpected install command: %v", calls[0])
	}
	if strings.Join(calls[1], " ") != "/claude plugin update "+ClaudePluginID+" --scope user --json -y" {
		t.Fatalf("unexpected update command: %v", calls[1])
	}
	marketplaceJSON, err := os.ReadFile(filepath.Join(home, ClaudePluginDirName, ".claude-plugin", "marketplace.json"))
	if err != nil || strings.Count(string(marketplaceJSON), `"version": "1.2.3"`) != 2 {
		t.Fatalf("marketplace versions were not updated: %s (%v)", marketplaceJSON, err)
	}
}

func TestInstallClaudeModDryRunDoesNotWriteOrRun(t *testing.T) {
	home := t.TempDir()
	calls := 0
	changes, err := InstallClaudeMod(home, filepath.Join(home, ".claude", "settings.json"), "/claude", "/agent-office", "dev", testClaudeModAssets(), true,
		func(string, ...string) ([]byte, error) { calls++; return nil, nil })
	if err != nil || len(changes) == 0 || calls != 0 {
		t.Fatalf("changes=%v calls=%d err=%v", changes, calls, err)
	}
	if _, err := os.Stat(filepath.Join(home, ClaudePluginDirName)); !os.IsNotExist(err) {
		t.Fatalf("dry run wrote plugin files: %v", err)
	}
}

func TestInstallClaudeModRepeatIsIdempotent(t *testing.T) {
	home := t.TempDir()
	settingsPath := filepath.Join(home, ".claude", "settings.json")
	var installCount, updateCount int
	run := func(_ string, args ...string) ([]byte, error) {
		joined := strings.Join(args, " ")
		switch {
		case strings.HasPrefix(joined, "plugin install "):
			installCount++
			if installCount == 1 {
				if err := os.MkdirAll(filepath.Dir(settingsPath), 0o700); err != nil {
					return nil, err
				}
				if err := os.WriteFile(settingsPath, []byte(`{"enabledPlugins":{"agent-office@agent-office":true}}`), 0o600); err != nil {
					return nil, err
				}
				return []byte(`{"message":"Successfully installed plugin"}`), nil
			}
			return []byte(`{"message":"Plugin already installed","configApplied":true}`), nil
		case strings.HasPrefix(joined, "plugin update "):
			updateCount++
			return []byte(`{"updateOutcome":"up_to_date"}`), nil
		default:
			return nil, errors.New("unexpected command")
		}
	}
	assets := testClaudeModAssets()
	if changes, err := InstallClaudeMod(home, settingsPath, "/claude", "/agent-office", "1.0.0", assets, false, run); err != nil || len(changes) == 0 {
		t.Fatalf("first install: changes=%v err=%v", changes, err)
	}
	if changes, err := InstallClaudeMod(home, settingsPath, "/claude", "/agent-office", "1.0.0", assets, false, run); err != nil || len(changes) != 0 {
		t.Fatalf("repeat install should be unchanged: changes=%v err=%v", changes, err)
	}
	if installCount != 2 || updateCount != 2 {
		t.Fatalf("install/update calls = %d/%d, want 2/2", installCount, updateCount)
	}
}

func TestClaudePluginCommandFailureIncludesCommandAndOutput(t *testing.T) {
	home := t.TempDir()
	_, err := InstallClaudeMod(home, filepath.Join(home, ".claude", "settings.json"), "/claude", "/agent-office", "dev", testClaudeModAssets(), false,
		func(_ string, args ...string) ([]byte, error) {
			return []byte("permission denied by plugin policy"), errors.New("exit status 1")
		})
	if err == nil || !strings.Contains(err.Error(), "claude plugin install") || !strings.Contains(err.Error(), "permission denied") {
		t.Fatalf("expected command and stderr in error, got %v", err)
	}
}

func TestUninstallClaudeModUninstallsOnlyItsMarketplace(t *testing.T) {
	home := t.TempDir()
	pluginDir := filepath.Join(home, ClaudePluginDirName)
	if err := os.MkdirAll(pluginDir, 0o700); err != nil {
		t.Fatal(err)
	}
	var calls []string
	run := func(_ string, args ...string) ([]byte, error) {
		calls = append(calls, strings.Join(args, " "))
		switch strings.Join(args, " ") {
		case "plugin list --json":
			return []byte(`[{"id":"` + ClaudePluginID + `"}]`), nil
		case "plugin marketplace list --json":
			return []byte(`[ {"name":"agent-office","path":"` + filepath.ToSlash(pluginDir) + `"}, {"name":"other","path":"/other"} ]`), nil
		default:
			return []byte(`{"outcome":"ok"}`), nil
		}
	}
	changes, err := UninstallClaudeMod(home, "/claude", false, run)
	if err != nil {
		t.Fatal(err)
	}
	if len(changes) != 3 {
		t.Fatalf("unexpected changes: %v", changes)
	}
	want := []string{
		"plugin list --json",
		"plugin uninstall " + ClaudePluginID + " --scope user --json -y",
		"plugin marketplace list --json",
		"plugin marketplace remove agent-office --scope user --json",
	}
	if strings.Join(calls, "\n") != strings.Join(want, "\n") {
		t.Fatalf("commands = %v, want %v", calls, want)
	}
	if _, err := os.Stat(pluginDir); !os.IsNotExist(err) {
		t.Fatalf("plugin dir remains: %v", err)
	}
}

func TestUninstallClaudeModWithoutCLIStillRemovesFiles(t *testing.T) {
	home := t.TempDir()
	pluginDir := filepath.Join(home, ClaudePluginDirName)
	if err := os.MkdirAll(pluginDir, 0o700); err != nil {
		t.Fatal(err)
	}
	calls := 0
	changes, err := UninstallClaudeMod(home, "", false, func(string, ...string) ([]byte, error) { calls++; return nil, errors.New("must not run") })
	if err != nil || calls != 0 {
		t.Fatalf("changes=%v calls=%d err=%v", changes, calls, err)
	}
	if _, err := os.Stat(pluginDir); !os.IsNotExist(err) {
		t.Fatalf("plugin dir remains: %v", err)
	}
}

func TestUninstallClaudeModRepeatedCallIsUnchanged(t *testing.T) {
	home := t.TempDir()
	pluginDir := filepath.Join(home, ClaudePluginDirName)
	if err := os.MkdirAll(pluginDir, 0o700); err != nil {
		t.Fatal(err)
	}

	changes, err := UninstallClaudeMod(home, "", false, nil)
	if err != nil || len(changes) != 1 {
		t.Fatalf("first uninstall: changes=%v err=%v", changes, err)
	}
	changes, err = UninstallClaudeMod(home, "", false, nil)
	if err != nil || len(changes) != 0 {
		t.Fatalf("repeat uninstall should be unchanged: changes=%v err=%v", changes, err)
	}
}

func TestUninstallClaudeModRemovesFilesAfterCLIError(t *testing.T) {
	home := t.TempDir()
	pluginDir := filepath.Join(home, ClaudePluginDirName)
	if err := os.MkdirAll(pluginDir, 0o700); err != nil {
		t.Fatal(err)
	}
	changes, err := UninstallClaudeMod(home, "/claude", false, func(_ string, args ...string) ([]byte, error) {
		return []byte("plugin database unavailable"), errors.New("exit status 1")
	})
	if err == nil || !strings.Contains(err.Error(), "plugin list") {
		t.Fatalf("expected plugin CLI error, got %v", err)
	}
	if _, statErr := os.Stat(pluginDir); !os.IsNotExist(statErr) {
		t.Fatalf("plugin dir remains: %v; changes=%v", statErr, changes)
	}
}

func TestUninstallClaudeModDryRun(t *testing.T) {
	calls := 0
	changes, err := UninstallClaudeMod(t.TempDir(), "/claude", true,
		func(string, ...string) ([]byte, error) { calls++; return nil, nil })
	if err != nil || len(changes) == 0 || calls != 0 {
		t.Fatalf("changes=%v calls=%d err=%v", changes, calls, err)
	}
}

func testClaudeModAssets() fs.FS {
	return fstest.MapFS{
		".claude-plugin/plugin.json":      {Data: []byte(`{"name":"agent-office","version":"0.1.0"}`)},
		".claude-plugin/marketplace.json": {Data: []byte(`{"metadata":{"version":"0.1.0"},"plugins":[{"name":"agent-office","version":"0.1.0"}]}`)},
		"hooks/hooks.json":                {Data: []byte(`{"modules":["./register.ts"]}`)},
		"hooks/register.ts":               {Data: []byte("export function register() {}\n")},
	}
}
