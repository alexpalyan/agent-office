package hire

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestDeveloperRoleAgentArgumentsReachCommandsSafely(t *testing.T) {
	developer, reviewer := builtInRole("developer"), builtInRole("reviewer")
	cases := []struct {
		name  string
		role  Role
		agent string
		want  []string
	}{
		{name: "Gemini auto edit", role: developer, agent: "gemini", want: []string{"--approval-mode", "auto_edit", "--prompt-interactive", "Role:\n" + developer.Prompt + "\n\nTask:\nwork"}},
		{name: "Claude accept edits precedes prompt separator", role: developer, agent: "claude", want: []string{"--permission-mode", "acceptEdits", "--append-system-prompt-file", "/private/role.md", "--", "work"}},
		{name: "Codex unchanged", role: developer, agent: "codex", want: []string{"-c", `developer_instructions="` + developer.Prompt + `"`, "--", "work"}},
		{name: "reviewer has no Gemini flags", role: reviewer, agent: "gemini", want: []string{"--prompt-interactive", "Role:\n" + reviewer.Prompt + "\n\nTask:\nwork"}},
		{name: "reviewer has no Claude flags", role: reviewer, agent: "claude", want: []string{"--append-system-prompt-file", "/private/role.md", "--", "work"}},
		{name: "reviewer has no Codex flags", role: reviewer, agent: "codex", want: []string{"-c", `developer_instructions="` + reviewer.Prompt + `"`, "--", "work"}},
		{name: "reviewer has no agy flags", role: reviewer, agent: "agy", want: []string{"--prompt-interactive", "Role:\n" + reviewer.Prompt + "\n\nTask:\nwork"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			launch := launchFile{Agent: tc.agent, Model: "default", Role: tc.role.Prompt, AgentArgs: tc.role.Args[tc.agent], Task: "work"}
			got, _, err := buildCommand(launch, "/private/role.md", "/bin/agent")
			if err != nil || !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("buildCommand args=%q err=%v, want %q", got, err, tc.want)
			}
		})
	}
}

func TestValidateRoleArgsAllowsOnlyListedSeparatePairs(t *testing.T) {
	allowed := map[string][]string{
		"gemini": {"--approval-mode", "default", "--approval-mode", "auto_edit", "--approval-mode", "plan"},
		"claude": {"--permission-mode", "default", "--permission-mode", "acceptEdits", "--permission-mode", "plan"},
		"codex":  {"--sandbox", "read-only", "--sandbox", "workspace-write"},
	}
	for agent, args := range allowed {
		for i := 0; i < len(args); i += 2 {
			if err := validateRoleArgs(agent, args[i:i+2]); err != nil {
				t.Errorf("allowed %s args %q: %v", agent, args[i:i+2], err)
			}
		}
	}
	for _, tc := range []struct {
		agent string
		args  []string
	}{
		{"gemini", []string{"--yolo"}},
		{"gemini", []string{"--approval-mode=auto_edit"}},
		{"gemini", []string{"--approval-mode"}},
		{"gemini", []string{"--approval-mode", "auto_edit", "--approval-mode", "plan"}},
		{"gemini", []string{"--permission-mode", "acceptEdits"}},
		{"claude", []string{"--dangerously-skip-permissions"}},
		{"claude", []string{"--permission-mode", "bypassPermissions"}},
		{"claude", []string{"--permission-mode", "acceptEdits", "--permission-mode", "plan"}},
		{"codex", []string{"--sandbox", "danger-full-access"}},
		{"codex", []string{"--yolo"}},
		{"agy", []string{"--approval-mode", "auto_edit"}},
	} {
		if err := validateRoleArgs(tc.agent, tc.args); !errors.Is(err, errInvalidRoleArgs) {
			t.Errorf("forbidden %s args %q error=%v", tc.agent, tc.args, err)
		}
	}
}

func TestRolesFileCannotDefineArgsEvenEmpty(t *testing.T) {
	for _, value := range []string{`{"args":{"gemini":["--yolo"]}}`, `{"args":{}}`, `{"args":[]}`} {
		home := t.TempDir()
		data := `[{"id":"custom","name":"Custom","prompt":"Use a synthetic task",` + strings.TrimPrefix(value, "{")
		if err := os.WriteFile(filepath.Join(home, RolesFileName), []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := LoadRoles(home); err == nil {
			t.Errorf("roles file with %s was accepted", value)
		}
	}
}

func TestBuiltInRoleArgsAreIncludedInJSONCatalog(t *testing.T) {
	data, err := json.Marshal(BuiltInRoles())
	if err != nil {
		t.Fatal(err)
	}
	var roles []Role
	if err := json.Unmarshal(data, &roles); err != nil {
		t.Fatal(err)
	}
	developer := builtInRole("developer")
	if !reflect.DeepEqual(roles[1].Args, developer.Args) || !strings.Contains(string(data), `"args":{"claude":["--permission-mode","acceptEdits"],"gemini":["--approval-mode","auto_edit"]}`) {
		t.Fatalf("developer role args missing from catalog JSON: %s", data)
	}
}

func TestTamperedLaunchRoleArgsStopBeforeAgentLookupOrExecution(t *testing.T) {
	home := t.TempDir()
	id := strings.Repeat("a", 32)
	created := time.Now().UTC()
	if err := WriteLegacyLaunch(home, id, launchFile{Agent: "gemini", Model: "default", Role: "role", AgentArgs: []string{"--yolo"}, Task: "synthetic", CreatedAt: created}); err != nil {
		t.Fatal(err)
	}
	launch, err := ConsumeLegacyLaunch(home, id, created.Add(time.Second))
	if err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(home, "agent-ran")
	program := filepath.Join(home, "gemini")
	if err := os.WriteFile(program, []byte("#!/bin/sh\ntouch "+marker+"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", home)
	if _, _, _, err := prepareAgentLaunch(home, id, launch); !errors.Is(err, errInvalidRoleArgs) {
		t.Fatalf("prepareAgentLaunch error=%v, want invalid-role-args", err)
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("agent ran despite invalid launch args: %v", err)
	}
}

func builtInRole(id string) Role {
	for _, role := range BuiltInRoles() {
		if role.ID == id {
			return role
		}
	}
	return Role{}
}
