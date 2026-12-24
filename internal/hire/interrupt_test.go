package hire

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func interruptFixture(t *testing.T, name string) string {
	t.Helper()
	_, source, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("could not locate test source")
	}
	return filepath.Join(filepath.Dir(source), "..", "control", "testdata", name)
}

func TestRunInterruptSendsOneEscapeAndIgnoresZenttyBusyAfterward(t *testing.T) {
	t.Setenv("ZENTTY_PANE_ID", "")
	t.Setenv("AGENT_OFFICE_HIRED", "")
	if os.PathSeparator != '/' {
		t.Skip("shell fixture is Unix-only")
	}
	bin := t.TempDir()
	marker := filepath.Join(bin, "interrupted")
	keys := filepath.Join(bin, "keys")
	cli := filepath.Join(bin, "zentty")
	script := "#!/bin/sh\ncase \"$*\" in\n" +
		"  *'list --include-control-token'*) printf '%s\\n' '[{\"id\":\"" + testHiredPane + "\",\"worklaneID\":\"" + testHiredWL + "\",\"title\":\"agent\",\"controlToken\":\"token\",\"agentStatus\":\"running\",\"agentTool\":\"codex\"}]' ;;\n" +
		"  *'pane read '*) if [ -f '" + marker + "' ]; then cat '" + interruptFixture(t, "codex-interrupted.txt") + "'; else cat '" + interruptFixture(t, "codex-running.txt") + "'; fi ;;\n" +
		"  *'pane send-key '*) echo Escape >> '" + keys + "'; touch '" + marker + "' ;;\n" +
		"  *) exit 2 ;;\nesac\n"
	if err := os.WriteFile(cli, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	result, err := RunInterrupt(context.Background(), cli, "/tmp/zentty.sock", testHiredWL, testHiredPane, time.Second, t.TempDir())
	if err != nil {
		t.Fatalf("RunInterrupt: %v", err)
	}
	if result.Status != "interrupted" || result.PaneID != testHiredPane {
		t.Fatalf("result=%+v", result)
	}
	data, err := os.ReadFile(keys)
	if err != nil || strings.TrimSpace(string(data)) != "Escape" {
		t.Fatalf("keys=%q err=%v; want exactly one Escape", data, err)
	}
}

func TestRunInterruptIdleAndExitedDoNotSendKeys(t *testing.T) {
	t.Setenv("ZENTTY_PANE_ID", "")
	t.Setenv("AGENT_OFFICE_HIRED", "")
	if os.PathSeparator != '/' {
		t.Skip("shell fixture is Unix-only")
	}
	for _, tc := range []struct{ name, status, want string }{{"idle", "idle", "idle"}, {"exited", "exited", "pane-exited"}} {
		t.Run(tc.name, func(t *testing.T) {
			bin := t.TempDir()
			keys := filepath.Join(bin, "keys")
			cli := filepath.Join(bin, "zentty")
			script := "#!/bin/sh\ncase \"$*\" in\n" +
				"  *'list --include-control-token'*) printf '%s\\n' '[{\"id\":\"" + testHiredPane + "\",\"worklaneID\":\"" + testHiredWL + "\",\"title\":\"agent\",\"controlToken\":\"token\",\"agentStatus\":\"" + tc.status + "\",\"agentTool\":\"claude\"}]' ;;\n" +
				"  *'pane read '*) echo idle ;;\n  *'pane send-key '*) echo Escape >> '" + keys + "' ;;\n  *) exit 2 ;;\nesac\n"
			if err := os.WriteFile(cli, []byte(script), 0700); err != nil {
				t.Fatal(err)
			}
			result, err := RunInterrupt(context.Background(), cli, "/tmp/zentty.sock", testHiredWL, testHiredPane, time.Second, t.TempDir())
			if tc.want == "pane-exited" {
				if err == nil || err.Error() != tc.want {
					t.Fatalf("err=%v want %s", err, tc.want)
				}
			} else if err != nil || result.Status != tc.want {
				t.Fatalf("result=%+v err=%v", result, err)
			}
			if _, err := os.Stat(keys); !os.IsNotExist(err) {
				t.Fatalf("unexpected Escape: %v", err)
			}
		})
	}
}

func TestRunInterruptWaitingMenuAndTimeoutSendExactlyOneEscape(t *testing.T) {
	t.Setenv("ZENTTY_PANE_ID", "")
	t.Setenv("AGENT_OFFICE_HIRED", "")
	if os.PathSeparator != '/' {
		t.Skip("shell fixture is Unix-only")
	}
	for _, tc := range []struct {
		name, status, before string
		completes            bool
	}{
		{name: "waiting menu", status: "needs-input", before: interruptFixture(t, "codex-permission-menu.txt"), completes: true},
		{name: "timeout", status: "running", before: interruptFixture(t, "codex-running.txt")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bin := t.TempDir()
			marker := filepath.Join(bin, "interrupted")
			keys := filepath.Join(bin, "keys")
			cli := filepath.Join(bin, "zentty")
			after := "cat " + tc.before
			if tc.completes {
				after = "cat " + interruptFixture(t, "codex-interrupted.txt")
			}
			script := "#!/bin/sh\ncase \"$*\" in\n" +
				"  *'list --include-control-token'*) printf '%s\\n' '[{\"id\":\"" + testHiredPane + "\",\"worklaneID\":\"" + testHiredWL + "\",\"title\":\"agent\",\"controlToken\":\"token\",\"agentStatus\":\"" + tc.status + "\",\"agentTool\":\"codex\"}]' ;;\n" +
				"  *'pane read '*) if [ -f '" + marker + "' ]; then " + after + "; else cat " + tc.before + "; fi ;;\n" +
				"  *'pane send-key '*) echo Escape >> '" + keys + "'; touch '" + marker + "' ;;\n  *) exit 2 ;;\nesac\n"
			if err := os.WriteFile(cli, []byte(script), 0700); err != nil {
				t.Fatal(err)
			}
			timeout := time.Second
			if !tc.completes {
				timeout = 30 * time.Millisecond
			}
			result, err := RunInterrupt(context.Background(), cli, "/tmp/zentty.sock", testHiredWL, testHiredPane, timeout, t.TempDir())
			if tc.completes {
				if err != nil || result.Status != "interrupted" {
					t.Fatalf("result=%+v err=%v", result, err)
				}
			} else if err == nil || err.Error() != "interrupt-timeout" {
				t.Fatalf("err=%v, want interrupt-timeout", err)
			}
			data, readErr := os.ReadFile(keys)
			if readErr != nil || strings.TrimSpace(string(data)) != "Escape" {
				t.Fatalf("keys=%q err=%v; want one Escape", data, readErr)
			}
		})
	}
}

func TestRunAnswerInterruptSendsTextOnlyAfterInterruptCompletes(t *testing.T) {
	t.Setenv("ZENTTY_PANE_ID", "")
	t.Setenv("AGENT_OFFICE_HIRED", "")
	if os.PathSeparator != '/' {
		t.Skip("shell fixture is Unix-only")
	}
	for _, completes := range []bool{true, false} {
		name := "completed"
		if !completes {
			name = "interrupt timeout"
		}
		t.Run(name, func(t *testing.T) {
			bin := t.TempDir()
			marker := filepath.Join(bin, "interrupted")
			keys := filepath.Join(bin, "keys")
			sends := filepath.Join(bin, "sends")
			cli := filepath.Join(bin, "zentty")
			script := "#!/bin/sh\ncase \"$*\" in\n" +
				"  *'list --include-control-token'*) printf '%s\\n' '[{\"id\":\"" + testHiredPane + "\",\"worklaneID\":\"" + testHiredWL + "\",\"title\":\"agent\",\"controlToken\":\"token\",\"agentStatus\":\"running\",\"agentTool\":\"codex\"}]' ;;\n" +
				"  *'pane read '*) if [ -f '" + marker + "' ] && " + map[bool]string{true: "true", false: "false"}[completes] + "; then cat '" + interruptFixture(t, "codex-empty-input.txt") + "'; else cat '" + interruptFixture(t, "codex-running.txt") + "'; fi ;;\n" +
				"  *'pane send-key '*Escape*) echo Escape >> '" + keys + "'; touch '" + marker + "' ;;\n" +
				"  *'pane send-key '*Enter*) echo Enter >> '" + keys + "' ;;\n" +
				"  *'pane send '*) printf '%s\\n' \"$*\" >> '" + sends + "' ;;\n  *) exit 2 ;;\nesac\n"
			if err := os.WriteFile(cli, []byte(script), 0700); err != nil {
				t.Fatal(err)
			}
			timeout := time.Second
			if !completes {
				timeout = 30 * time.Millisecond
			}
			result, err := RunAnswerInterrupt(context.Background(), cli, "/tmp/zentty.sock", testHiredWL, testHiredPane, "follow up", timeout, t.TempDir())
			if completes {
				if err != nil || result.Status != "answered" {
					t.Fatalf("result=%+v err=%v", result, err)
				}
				data, e := os.ReadFile(sends)
				if e != nil || !strings.Contains(string(data), "follow up") {
					t.Fatalf("sends=%q err=%v", data, e)
				}
			} else {
				if err == nil || err.Error() != "interrupt-timeout" {
					t.Fatalf("err=%v, want interrupt-timeout", err)
				}
				if _, e := os.Stat(sends); !os.IsNotExist(e) {
					t.Fatalf("follow-up was sent after timeout: %v", e)
				}
			}
			data, e := os.ReadFile(keys)
			want := "Escape"
			if completes {
				want += "\nEnter"
			}
			if e != nil || strings.TrimSpace(string(data)) != want {
				t.Fatalf("keys=%q err=%v, want %q", data, e, want)
			}
		})
	}
}
