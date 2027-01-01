package hire

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/alexpalyan/agent-office/internal/zentty"
)

func TestCleanupRemovesOldPrivateAgentBinDirs(t *testing.T) {
	home := t.TempDir()
	launchID := "0123456789abcdef0123456789abcdef"
	dir := privateAgentBinDir(home, launchID)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-25 * time.Hour)
	if err := os.Chtimes(dir, old, old); err != nil {
		t.Fatal(err)
	}
	if err := Cleanup(home, time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(dir); !os.IsNotExist(err) {
		t.Fatalf("old private binary directory remains: %v", err)
	}
}

func TestBuildCommandKeepsTaskOutOfSplitArguments(t *testing.T) {
	task := "hello\n$(touch /tmp/should-not-run); --flag"
	role := "Do the role"
	cases := []struct {
		agent string
		want  []string
	}{
		{"claude", []string{"--append-system-prompt-file", "/private/role.md", "--", task}},
		{"codex", []string{"-c", `developer_instructions="Do the role"`, "--", task}},
		{"gemini", []string{"--prompt-interactive", "Role:\n" + role + "\n\nTask:\n" + task}},
		{"agy", []string{"--prompt-interactive", "Role:\nDo the role\n\nTask:\n" + task}},
	}
	for _, tc := range cases {
		launch := launchFile{Agent: tc.agent, Model: "default", Role: role, Task: task}
		got, _, err := buildCommand(launch, "/private/role.md", "/bin/agent")
		if err != nil {
			t.Fatalf("%s: %v", tc.agent, err)
		}
		if !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%s argv = %#v, want %#v", tc.agent, got, tc.want)
		}
	}
	for _, agent := range []string{"agy", "gemini"} {
		launch := launchFile{Agent: agent, Model: "default", Role: role}
		args, env, err := buildCommand(launch, "", "/bin/"+agent)
		if err != nil || len(args) != 0 || len(env) != 0 {
			t.Fatalf("empty %s task should send neither role nor environment: args=%q env=%v err=%v", agent, args, env, err)
		}
	}
}

func TestBuildCommandPassesSourceModelIDsAsSeparateArguments(t *testing.T) {
	cases := []struct {
		agent string
		model string
		want  []string
	}{
		{"codex", "gpt-6.3-astra", []string{"--model", "gpt-6.3-astra", "-c", `developer_instructions="Do the role"`, "--", "work"}},
		{"agy", "gemini-4-neon-high", []string{"--model", "gemini-4-neon-high", "--prompt-interactive", "Role:\nDo the role\n\nTask:\nwork"}},
	}
	for _, tc := range cases {
		got, _, err := buildCommand(launchFile{Agent: tc.agent, Model: tc.model, Role: "Do the role", Task: "work"}, "/private/role.md", "/bin/agent")
		if err != nil {
			t.Fatalf("%s: %v", tc.agent, err)
		}
		if !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%s args = %#v, want %#v", tc.agent, got, tc.want)
		}
	}
}

func TestBuildCommandResumesEachSupportedAgent(t *testing.T) {
	cases := []struct {
		agent  string
		launch launchFile
		want   []string
	}{
		{agent: "claude", launch: launchFile{Agent: "claude", Model: "default", Role: "role", ResumeLatest: true}, want: []string{"--append-system-prompt-file", "/role.md", "--continue"}},
		{agent: "claude", launch: launchFile{Agent: "claude", Model: "default", Role: "role", ResumeSessionID: "claude:01234567-89ab-cdef-0123-456789abcdef"}, want: []string{"--append-system-prompt-file", "/role.md", "--resume", "01234567-89ab-cdef-0123-456789abcdef"}},
		{agent: "claude", launch: launchFile{Agent: "claude", Model: "default", Role: "role", ResumeSessionID: "claude:01234567-89ab-cdef-0123-456789abcdef", Task: "Continue with this task"}, want: []string{"--append-system-prompt-file", "/role.md", "--resume", "01234567-89ab-cdef-0123-456789abcdef", "--", "Continue with this task"}},
		{agent: "codex", launch: launchFile{Agent: "codex", Model: "default", Role: "role", ResumeLatest: true}, want: []string{"resume", "--last", "-c", `developer_instructions="role"`}},
		{agent: "codex", launch: launchFile{Agent: "codex", Model: "default", Role: "role", ResumeSessionID: "codex:01234567-89ab-cdef-0123-456789abcdef"}, want: []string{"resume", "01234567-89ab-cdef-0123-456789abcdef", "-c", `developer_instructions="role"`}},
		{agent: "codex", launch: launchFile{Agent: "codex", Model: "default", Role: "role", ResumeSessionID: "codex:01234567-89ab-cdef-0123-456789abcdef", Task: "Continue with this task"}, want: []string{"resume", "01234567-89ab-cdef-0123-456789abcdef", "-c", `developer_instructions="role"`, "--", "Continue with this task"}},
		{agent: "agy", launch: launchFile{Agent: "agy", Model: "default", Role: "role", ResumeLatest: true}, want: []string{"--continue"}},
		{agent: "agy", launch: launchFile{Agent: "agy", Model: "default", Role: "role", ResumeSessionID: "antigravity:01234567-89ab-cdef-0123-456789abcdef"}, want: []string{"--conversation", "01234567-89ab-cdef-0123-456789abcdef"}},
		{agent: "agy", launch: launchFile{Agent: "agy", Model: "default", Role: "role", ResumeLatest: true, Task: "Continue with this task"}, want: []string{"--continue", "--prompt-interactive", "Continue with this task"}},
		{agent: "agy", launch: launchFile{Agent: "agy", Model: "default", Role: "role", ResumeSessionID: "antigravity:01234567-89ab-cdef-0123-456789abcdef", Task: "Continue with this task"}, want: []string{"--conversation", "01234567-89ab-cdef-0123-456789abcdef", "--prompt-interactive", "Continue with this task"}},
	}
	for _, tc := range cases {
		t.Run(tc.agent+"/"+tc.want[len(tc.want)-1], func(t *testing.T) {
			args, _, err := buildCommand(tc.launch, "/role.md", "/bin/agent")
			if err != nil || !reflect.DeepEqual(args, tc.want) {
				t.Fatalf("args=%q err=%v, want %q", args, err, tc.want)
			}
		})
	}
}

func TestStartAllowsOnlyLaunchTupleAfterSplitSeparator(t *testing.T) {
	home := t.TempDir()
	setupHireTestState(t, home)
	var service *Service
	focus := Focus{CLI: "/bin/zentty", Socket: "/tmp/zentty.sock", WorklaneID: "wl_01234567-89ab-cdef-0123-456789abcdef", PaneID: "pn_01234567-89ab-cdef-0123-456789abcdef", PaneToken: strings.Repeat("b", 64)}
	service = NewService(home, "/private/agent-office", 3434, Dependencies{
		LookPath: func(name string) (string, error) { return "/bin/" + name, nil },
		Focus:    func(context.Context) (Focus, error) { return focus, nil },
		Target: func(_ context.Context, id string) (Focus, error) {
			if id != focus.WorklaneID {
				t.Fatalf("target Worklane = %q", id)
			}
			return focus, nil
		},
		Split: func(_ context.Context, _ string, _ []string, args []string) error {
			separator := -1
			for i, arg := range args {
				if arg == "--" {
					separator = i
					break
				}
			}
			want := []string{"/private/agent-office", "hire-run", "--home", home, "--port", "3434", filepath.Base(args[len(args)-1])}
			if separator < 0 || !reflect.DeepEqual(args[separator+1:], want) {
				t.Errorf("split argv after separator has untrusted extras: %#v", args)
			}
			client, _ := hiredStateClient(home)
			stored, claimErr := client.ClaimLaunch(args[len(args)-1])
			value, decodeErr := launchFromState(stored)
			if claimErr != nil || decodeErr != nil || !reflect.DeepEqual(value.AgentArgs, []string{"--permission-mode", "acceptEdits"}) {
				t.Errorf("server launch role args=%q claimErr=%v decodeErr=%v", value.AgentArgs, claimErr, decodeErr)
			}
			if err := client.ReadyLaunch(args[len(args)-1], "pn_11111111-2222-3333-4444-555555555555"); err != nil {
				t.Errorf("mark launch ready: %v", err)
			}
			return nil
		},
	})
	started, err := service.Start(context.Background(), Request{Agent: "claude", Model: "default", Effort: "default", Role: "developer", Task: "untrusted text\n; $(touch /tmp/x)", WorklaneID: focus.WorklaneID})
	if err != nil {
		t.Fatal(err)
	}
	if started.PaneID == "" || started.WorklaneID != focus.WorklaneID {
		t.Fatalf("unexpected result: %#v", started)
	}
	for _, dir := range []string{filepath.Join(home, "hire"), filepath.Join(home, "hired")} {
		if _, err := os.Stat(dir); !os.IsNotExist(err) {
			t.Fatalf("legacy hire state directory %q exists: %v", dir, err)
		}
	}
}

func TestStartRejectsUnknownFieldsByServiceAllowlist(t *testing.T) {
	s := NewService(t.TempDir(), "/bin/office", 3434, Dependencies{LookPath: func(name string) (string, error) { return "/bin/" + name, nil }})
	if _, err := s.Start(context.Background(), Request{Agent: "shell", Model: "default", Role: "developer"}); err == nil || err.Error() != "unknown-agent" {
		t.Fatalf("unknown agent error = %v", err)
	}
	if _, err := s.Start(context.Background(), Request{Agent: "claude", Model: "unlisted", Role: "developer"}); err == nil || err.Error() != "unknown-model" {
		t.Fatalf("unknown model error = %v", err)
	}
}

func TestStartRejectsInvalidServerRuntimeBeforeSplit(t *testing.T) {
	splitCalled := false
	s := NewService("relative-home", "/bin/office", 3434, Dependencies{
		LookPath: func(name string) (string, error) { return "/bin/" + name, nil },
		Split:    func(context.Context, string, []string, []string) error { splitCalled = true; return nil },
	})
	if _, err := s.Start(context.Background(), Request{Agent: "claude", Model: "default", Effort: "default", Role: "developer"}); err == nil || err.Error() != "launch-failed" {
		t.Fatalf("invalid runtime error = %v", err)
	}
	if splitCalled {
		t.Fatal("split called with invalid server runtime")
	}
}

func TestAgyRequiresPublishedComposedVariant(t *testing.T) {
	s := NewService(t.TempDir(), "/bin/office", 3434, Dependencies{
		LookPath: func(name string) (string, error) { return "/bin/" + name, nil },
		AgyModels: func(context.Context) ([]Model, error) {
			return parseAgyModels("gemini-4-neon-high\tGemini 4 Neon (High)\n")
		},
		Focus: func(context.Context) (Focus, error) {
			t.Fatal("focus lookup ran for unpublished composed id")
			return Focus{}, nil
		},
	})
	deadline := time.Now().Add(time.Second)
	for len(s.modelsFor("agy")) < 2 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if _, err := s.Start(context.Background(), Request{Agent: "agy", Model: "gemini-4-neon", Effort: "low", Role: "developer"}); err == nil || err.Error() != "unknown-effort" {
		t.Fatalf("unpublished composed model effort error = %v", err)
	}
}

func TestHiredRunSurvivesServiceRestartAndMapsSession(t *testing.T) {
	home := t.TempDir()
	setupHireTestState(t, home)
	paneID := "pn_01234567-89ab-cdef-0123-456789abcdef"
	worklaneID := "wl_01234567-89ab-cdef-0123-456789abcdef"
	boot, err := systemBootTime()
	if err != nil {
		t.Fatal(err)
	}
	if err := writeHiredPaneForTest(t, home, paneID, hiredPaneRecord{Agent: "claude", WorklaneID: worklaneID, PID: os.Getpid(), AgentPID: os.Getpid(), BootTime: boot, CreatedAt: time.Now().UTC()}); err != nil {
		t.Fatal(err)
	}
	if err := writeTestPaneSource(home, zentty.PaneRecord{SessionID: "claude-session", Tool: "claude", PaneID: paneID, Token: strings.Repeat("a", 64), Socket: "/tmp/zentty.sock", WorklaneID: worklaneID, CLI: "/usr/bin/zentty"}); err != nil {
		t.Fatal(err)
	}
	restarted := NewService(home, "/bin/office", 3434, Dependencies{LookPath: func(string) (string, error) { return "", os.ErrNotExist }})
	if !restarted.IsOfficeHiredSession("claude-session") || !restarted.HiredSessions()["claude-session"] {
		t.Fatal("hired pane mapping did not survive restart")
	}
}

func TestBuildCommandPassesReasoningEffortAsControlledArguments(t *testing.T) {
	claude, _, err := buildCommand(launchFile{Agent: "claude", Model: "default", Effort: "low", Role: "role", Task: "hello"}, "/private/role.md", "/bin/claude")
	if err != nil || !reflect.DeepEqual(claude, []string{"--append-system-prompt-file", "/private/role.md", "--effort", "low", "--", "hello"}) {
		t.Fatalf("Claude argv = %#v, %v", claude, err)
	}
	codexDefault, _, err := buildCommand(launchFile{Agent: "codex", Model: "gpt-6.3-astra", Effort: "default", Role: "role"}, "", "/bin/codex")
	if err != nil || containsArg(codexDefault, "model_reasoning_effort=\"default\"") {
		t.Fatalf("Codex default argv = %#v, %v", codexDefault, err)
	}
	codexHigh, _, err := buildCommand(launchFile{Agent: "codex", Model: "gpt-6.3-astra", Effort: "high", Role: "role"}, "", "/bin/codex")
	if err != nil || !containsArg(codexHigh, `model_reasoning_effort="high"`) {
		t.Fatalf("Codex high argv = %#v, %v", codexHigh, err)
	}
}

func TestValidateRequestUsesCodexModelDefaultEffort(t *testing.T) {
	models := []Model{
		{ID: "default", Name: "Default"},
		{ID: "gpt-medium", Name: "Medium", Efforts: []string{"default", "low", "medium", "high"}, DefaultEffort: "medium"},
		{ID: "gpt-no-default", Name: "No default", Efforts: []string{"default", "low", "high"}},
		{ID: "gpt-unsupported-default", Name: "Unsupported default", Efforts: []string{"default", "low", "high"}, DefaultEffort: "medium"},
	}
	s := NewService(t.TempDir(), "/bin/office", 3434, Dependencies{
		LookPath:    func(name string) (string, error) { return "/bin/" + name, nil },
		CodexModels: func() ([]Model, error) { return models, nil },
	})
	cases := []struct {
		name   string
		model  string
		effort string
		want   string
	}{
		{name: "model default effort", model: "gpt-medium", effort: "default", want: "medium"},
		{name: "explicit effort", model: "gpt-medium", effort: "high", want: "high"},
		{name: "default model", model: "default", effort: "default", want: ""},
		{name: "missing model default", model: "gpt-no-default", effort: "default", want: ""},
		{name: "unsupported model default", model: "gpt-unsupported-default", effort: "default", want: ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, _, _, got, err := s.validateRequestWithEnv(Request{Agent: "codex", Model: tc.model, Effort: tc.effort, Role: "developer"}, nil)
			if err != nil || got.Effort != tc.want {
				t.Fatalf("effective effort = %q, err=%v; want %q", got.Effort, err, tc.want)
			}
			args, _, err := buildCommand(launchFile{Agent: "codex", Model: tc.model, Effort: got.Effort, Role: "role"}, "", "/bin/codex")
			if err != nil || containsArg(args, `model_reasoning_effort="`+tc.want+`"`) != (tc.want != "") {
				t.Fatalf("Codex args = %#v, err=%v; effort %q", args, err, tc.want)
			}
			if tc.name == "model default effort" {
				resumeArgs, _, resumeErr := buildCommand(launchFile{Agent: "codex", Model: tc.model, Effort: got.Effort, Role: "role", ResumeLatest: true}, "", "/bin/codex")
				if resumeErr != nil || !containsArg(resumeArgs, `model_reasoning_effort="medium"`) {
					t.Fatalf("resumed Codex args = %#v, err=%v", resumeArgs, resumeErr)
				}
			}
		})
	}
	agy := NewService(t.TempDir(), "/bin/office", 3434, Dependencies{LookPath: func(name string) (string, error) { return "/bin/" + name, nil }})
	agy.models["agy"] = []Model{{
		ID: "gemini-4-neon", Name: "Gemini 4 Neon", Efforts: []string{"low", "medium", "high"}, DefaultEffort: "medium",
		VariantIDs: map[string]string{"low": "gemini-4-neon-low", "medium": "gemini-4-neon-medium", "high": "gemini-4-neon-high"},
	}}
	_, agyModel, _, agyRequest, err := agy.validateRequestWithEnv(Request{Agent: "agy", Model: "gemini-4-neon", Effort: "default", Role: "developer"}, nil)
	if err != nil || agyRequest.Effort != "medium" || agyModel.ID != "gemini-4-neon-medium" {
		t.Fatalf("agy default = model %q effort %q, err=%v; want medium variant", agyModel.ID, agyRequest.Effort, err)
	}
	agy.models["agy"][0].DefaultEffort = ""
	_, agyModel, _, agyRequest, err = agy.validateRequestWithEnv(Request{Agent: "agy", Model: "gemini-4-neon", Effort: "default", Role: "developer"}, nil)
	if err != nil || agyRequest.Effort != "low" || agyModel.ID != "gemini-4-neon-low" {
		t.Fatalf("agy first effort fallback = model %q effort %q, err=%v; want low variant", agyModel.ID, agyRequest.Effort, err)
	}
	for _, agent := range []string{"claude", "codex"} {
		t.Run(agent+" default model unchanged", func(t *testing.T) {
			_, _, _, got, err := s.validateRequestWithEnv(Request{Agent: agent, Model: "default", Effort: "default", Role: "developer"}, nil)
			if err != nil || got.Effort != "" {
				t.Fatalf("default model effort = %q, err=%v", got.Effort, err)
			}
		})
	}
	if _, _, _, _, err := s.validateRequestWithEnv(Request{Agent: "codex", Model: "default", Effort: "high", Role: "developer"}, nil); err == nil || err.Error() != "unknown-effort" {
		t.Fatalf("explicit effort on model without effort levels error = %v; want unknown-effort", err)
	}
	for _, tc := range []struct {
		name  string
		agent string
	}{
		{name: "Claude", agent: "claude"},
		{name: "agy", agent: "agy"},
	} {
		t.Run(tc.name+" default unchanged", func(t *testing.T) {
			args, _, err := buildCommand(launchFile{Agent: tc.agent, Model: "default", Effort: "default", Role: "role"}, "/role.md", "/bin/"+tc.agent)
			if err != nil || containsArg(args, `model_reasoning_effort="medium"`) {
				t.Fatalf("%s default args = %#v, err=%v", tc.agent, args, err)
			}
		})
	}
}

func containsArg(args []string, expected string) bool {
	for _, arg := range args {
		if arg == expected {
			return true
		}
	}
	return false
}

func TestParseRunnerArgsValidatesServerHomeAndPort(t *testing.T) {
	id := strings.Repeat("a", 32)
	home, port, gotID, err := ParseRunnerArgs([]string{"--home", "/tmp/office", "--port", "3434", id})
	if err != nil || home != "/tmp/office" || port != 3434 || gotID != id {
		t.Fatalf("parsed config = %q %d %q, %v", home, port, gotID, err)
	}
	for _, args := range [][]string{
		{"--home", "relative", "--port", "3434", id},
		{"--home", "/tmp/office\nattack", "--port", "3434", id},
		{"--home", "/tmp/office", "--port", "0", id},
		{"--home", "/tmp/office", "--port", "65536", id},
		{"--home", "/tmp/office", "--port", "3434", "../bad"},
		{"--home", "/tmp/office", "--port", "3434", id, "extra"},
	} {
		if _, _, _, err := ParseRunnerArgs(args); err == nil {
			t.Errorf("accepted invalid args: %#v", args)
		}
	}
}
