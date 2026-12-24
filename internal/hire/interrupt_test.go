package hire

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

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
		"  *'list --include-control-token'*) printf '%s\\n' '[{\"id\":\"" + testHiredPane + "\",\"worklaneID\":\"" + testHiredWL + "\",\"title\":\"agent\",\"controlToken\":\"token\",\"agentStatus\":\"running\",\"agentTool\":\"claude\"}]' ;;\n" +
		"  *'pane read '*) if [ -f '" + marker + "' ]; then echo '[Request interrupted by user]'; else echo working; fi ;;\n" +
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
