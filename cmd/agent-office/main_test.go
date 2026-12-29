package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/alexpalyan/agent-office/internal/agy"
	"github.com/alexpalyan/agent-office/internal/auth"
	"github.com/alexpalyan/agent-office/internal/chat"
	"github.com/alexpalyan/agent-office/internal/config"
	"github.com/alexpalyan/agent-office/internal/control"
	"github.com/alexpalyan/agent-office/internal/hire"
	"github.com/alexpalyan/agent-office/internal/hook"
	"github.com/alexpalyan/agent-office/internal/install"
	"github.com/alexpalyan/agent-office/internal/state"
	"github.com/alexpalyan/agent-office/internal/statedb"
	"github.com/alexpalyan/agent-office/internal/zentty"
)

func TestAnswerInterruptRejectsPromptMode(t *testing.T) {
	if os.Getenv("AGENT_OFFICE_TEST_BAD_INTERRUPT_PROMPT") == "1" {
		runAnswerCLI([]string{"pn_01234567-89ab-cdef-0123-456789abcdef", "--interrupt", "--prompt", "prompt", "1"})
		return
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestAnswerInterruptRejectsPromptMode$")
	cmd.Env = append(os.Environ(), "AGENT_OFFICE_TEST_BAD_INTERRUPT_PROMPT=1")
	output, err := cmd.CombinedOutput()
	exit, ok := err.(*exec.ExitError)
	if !ok || exit.ExitCode() != 1 || !strings.Contains(string(output), `"reason":"bad-request"`) {
		t.Fatalf("exit=%v output=%s; want bad-request and exit 1", err, output)
	}
}

func TestCLIStatePaneSourceFindsMissingAndUnavailable(t *testing.T) {
	defer zentty.SetPaneSource(nil)
	home := t.TempDir()
	key := "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	const paneJSON = `{"origin":"work","sessionId":"known","tool":"claude","paneId":"pn_12345678-1234-1234-1234-123456789abc","worklaneId":"wl_12345678-1234-1234-1234-123456789abc","socket":"/tmp/zentty.sock","cli":"/usr/bin/zentty","token":"0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef","updatedAt":1}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if r.Header.Get("X-Office-Signature") != hook.SignBytes(key, r.Method, r.URL.RequestURI(), r.Header.Get("X-Office-Timestamp"), body) {
			http.Error(w, "signature", http.StatusUnauthorized)
			return
		}
		switch r.URL.Path {
		case "/state/panes":
			_, _ = w.Write([]byte(`{"panes":[` + paneJSON + `]}`))
		case "/state/panes/known":
			_, _ = w.Write([]byte(paneJSON))
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"reason":"not-found"}`))
		}
	}))
	defer srv.Close()
	if err := auth.WriteClientConfig(home, auth.ClientConfig{Name: "work", URL: srv.URL, Key: key}); err != nil {
		t.Fatal(err)
	}
	if err := setClientPaneSource(home); err != nil {
		t.Fatal(err)
	}
	record, ok, err := zentty.LookupPaneRecord(home, "known")
	if err != nil || !ok || record.SessionID != "known" {
		t.Fatalf("found pane=%+v ok=%v err=%v", record, ok, err)
	}
	if _, ok, err := zentty.LookupPaneRecord(home, "missing"); ok || err != nil {
		t.Fatalf("missing pane ok=%v err=%v", ok, err)
	}
	zentty.SetPaneSource(nil)
	if err := auth.WriteClientConfig(home, auth.ClientConfig{Name: "work", URL: "http://127.0.0.1:1", Key: key}); err != nil {
		t.Fatal(err)
	}
	if err := setClientPaneSource(home); err == nil || !strings.Contains(err.Error(), "server-unavailable") {
		t.Fatalf("unavailable error=%v", err)
	}
}

func TestPreparePromptQueuePrunesExpiredPromptsAndClearsInterrupts(t *testing.T) {
	home := t.TempDir()
	db, err := statedb.Open(home)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	now := time.Now()
	if err := db.PutPrompt(statedb.Prompt{ID: "fresh", SessionID: "session", Text: "keep", CreatedAt: now.UnixMilli()}); err != nil {
		t.Fatal(err)
	}
	if err := db.PutPrompt(statedb.Prompt{ID: "expired", SessionID: "session", Text: "drop", CreatedAt: now.Add(-chat.PromptTTL).UnixMilli()}); err != nil {
		t.Fatal(err)
	}
	if err := db.PutInterrupt(statedb.Interrupt{SessionID: "session", CreatedAt: now.UnixMilli()}); err != nil {
		t.Fatal(err)
	}
	q, err := preparePromptQueue(db)
	if err != nil {
		t.Fatal(err)
	}
	items, err := q.List("session")
	if err != nil || len(items) != 1 || items[0].ID != "fresh" {
		t.Fatalf("prompts after startup = %+v err=%v, want fresh prompt only", items, err)
	}
	interrupts, err := db.ListInterrupts()
	if err != nil || len(interrupts) != 0 {
		t.Fatalf("interrupts after startup = %+v err=%v, want empty", interrupts, err)
	}
}

func TestInteractionErrorPayloadIncludesScreen(t *testing.T) {
	payload := interactionErrorPayload(&hire.ScreenError{Reason: "agent-not-started", Screen: "Codex editor state"})
	if payload["status"] != "error" || payload["reason"] != "agent-not-started" || payload["screen"] != "Codex editor state" {
		t.Fatalf("interaction error payload = %#v", payload)
	}
}

func TestHireCLIInvalidBinPayloadUsesStableReasonAndDetail(t *testing.T) {
	detail := `invalid-agent-bin: --bin="relative/codex" (path must be absolute)`
	stderr, payload := hireCLIErrorPayload(detail)
	if stderr != detail || payload["reason"] != "invalid-agent-bin" || payload["detail"] != detail || payload["status"] != "error" {
		t.Fatalf("stderr=%q payload=%#v", stderr, payload)
	}
}

func TestWaitAndAnswerHelp(t *testing.T) {
	waitOutput := captureStdout(t, func() { runWaitCLI([]string{"--help"}) })
	answerOutput := captureStdout(t, func() { runAnswerCLI([]string{"--help"}) })
	dismissOutput := captureStdout(t, func() { runDismissCLI([]string{"--help"}) })
	interruptOutput := captureStdout(t, func() { runInterruptCLI([]string{"--help"}) })
	hiredOutput := captureStdout(t, func() { runHiredCLI([]string{"--help"}) })
	for _, want := range []string{"Usage: agent-office wait", "--for STATES", "--timeout DURATION", "--tail LINES", `"event":"waiting"`, `"options":[]`, `"event":"timeout"`, "Exit codes: 0", "1 error", "2 timeout", "invalid-pane", "no-agent"} {
		if !strings.Contains(waitOutput, want) {
			t.Errorf("wait --help missing %q:\n%s", want, waitOutput)
		}
	}
	for _, want := range []string{"Usage: agent-office answer", "--prompt <promptId>", "-- <text>", `"status":"answered"`, `"status":"error"`, "Exit codes: 0", "1 error", "2 timeout", "hired-cannot-answer", "composer-not-empty", "session-open-elsewhere", "agent-not-started"} {
		if !strings.Contains(answerOutput, want) {
			t.Errorf("answer --help missing %q:\n%s", want, answerOutput)
		}
	}
	if !strings.Contains(dismissOutput, "Usage: agent-office dismiss <paneId>") || !strings.Contains(dismissOutput, "hired-cannot-dismiss") {
		t.Errorf("dismiss --help missing usage or error reason:\n%s", dismissOutput)
	}
	for _, want := range []string{"Usage: agent-office interrupt <paneId>", "--timeout duration", "Exit codes: 0 interrupted", "does not stop background processes"} {
		if !strings.Contains(interruptOutput, want) {
			t.Errorf("interrupt --help missing %q:\n%s", want, interruptOutput)
		}
	}
	if !strings.Contains(answerOutput, "--interrupt") || !strings.Contains(answerOutput, "--timeout DURATION") || !strings.Contains(answerOutput, "background processes it started can keep running") {
		t.Errorf("answer --help missing interrupt options:\n%s", answerOutput)
	}
	if !strings.Contains(hiredOutput, "resumeFailed") {
		t.Errorf("hired --help does not document resumeFailed:\n%s", hiredOutput)
	}
	if !strings.Contains(hire.CLIHelp(), "agent-office hired") || !strings.Contains(hire.CLIHelp(), "full paneId") {
		t.Error("hire --help does not direct users to the full pane ID from hired")
	}
	if !helpFlagRequested([]string{"pn_example", "--help"}) || helpFlagRequested([]string{"pn_example", "--", "--help"}) {
		t.Fatal("help flag parsing did not stop at the text delimiter")
	}
}

func captureStdout(t *testing.T, fn func()) string {
	t.Helper()
	old := os.Stdout
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stdout = w
	fn()
	_ = w.Close()
	os.Stdout = old
	out, err := io.ReadAll(r)
	_ = r.Close()
	if err != nil {
		t.Fatal(err)
	}
	return string(out)
}

func TestProcessAgyLogEntryChecksSurfacedScreenAndClearsResolvedMenu(t *testing.T) {
	const sessionID = "antigravity:log-session"
	office := state.NewOffice(120, nil, nil, nil)
	_, _ = office.IngestEvent(map[string]any{
		"type": "session_started", "sessionId": sessionID, "client": "antigravity",
	})
	_, _ = office.IngestEvent(map[string]any{
		"type": "agent_working", "sessionId": sessionID, "tool": "run_command", "step": 9,
	})
	calls := make(chan int, 2)
	attempt := 0
	processAgyLogEntry(office, agy.LogEntry{Kind: "surfacing", Step: 9}, func(ctx context.Context, id string) (*control.ScreenMenu, control.Result) {
		if id != sessionID {
			t.Errorf("inspected session = %q, want %q", id, sessionID)
		}
		if deadline, ok := ctx.Deadline(); !ok || time.Until(deadline) > agyMenuInspectTimeout {
			t.Errorf("inspect attempt must have its own short timeout")
		}
		attempt++
		calls <- attempt
		if attempt == 1 {
			return nil, control.Result{Reason: "no-menu"}
		}
		return &control.ScreenMenu{
			Kind: "agy-permission", Question: "Grant requested permission?",
			Options: []control.ScreenOption{{Key: "1", Label: "Yes", Safe: true, Selected: true}, {Key: "2", Label: "No", Safe: true}},
		}, control.Result{OK: true}
	})
	for want := 1; want <= 2; want++ {
		select {
		case got := <-calls:
			if got != want {
				t.Fatalf("inspect attempt = %d, want %d", got, want)
			}
		case <-time.After(2 * time.Second):
			t.Fatalf("timed out waiting for inspect attempt %d", want)
		}
	}
	var session state.Session
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		session = office.SessionsList(false)[0]
		if session.Main.NeedsYou != nil && session.Main.NeedsYou.Kind == "screen-menu" {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if session.Main.NeedsYou == nil || session.Main.NeedsYou.Kind != "screen-menu" {
		t.Fatalf("surfacing did not replace fallback with screen menu: %+v", session.Main)
	}

	processAgyLogEntry(office, agy.LogEntry{Kind: "resolved", ConversationID: "log-session", Step: 9}, nil)
	session = office.SessionsList(false)[0]
	if session.Main.State != "working" || session.Main.NeedsYou != nil {
		t.Fatalf("resolved did not clear screen menu: %+v", session.Main)
	}
}

func execDoctorTest(rt config.Runtime, paths install.Paths, healthFn func(string, int) healthCheckResult, out *bytes.Buffer) {
	execDoctorWithClaude(rt, paths, healthFn, out,
		func(string) (string, error) { return "/fake/claude", nil },
		func(string, ...string) ([]byte, error) { return []byte("[]"), nil },
	)
}

func TestInstallHooksPrintsSeparateAntigravityStatusLineResult(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("AGENT_OFFICE_HOME", filepath.Join(home, ".agent-office"))
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}

	oldStdout := os.Stdout
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stdout = w
	runInstallHooks([]string{"--tool", "antigravity", "--dry-run", "--bin-path", exe}, false)
	_ = w.Close()
	os.Stdout = oldStdout
	output, err := io.ReadAll(r)
	_ = r.Close()
	if err != nil {
		t.Fatal(err)
	}
	text := string(output)
	hooksRow := "[antigravity] would update (" + filepath.Join(home, ".gemini", "config", "hooks.json") + ")"
	statusRow := "[antigravity] would update (" + filepath.Join(home, ".gemini", "antigravity-cli", "settings.json") + ")"
	if !strings.Contains(text, hooksRow) || !strings.Contains(text, statusRow) || !strings.Contains(text, "  - set statusLine") {
		t.Fatalf("expected separate hook and statusLine output with the statusLine change, got:\n%s", text)
	}
	if strings.Index(text, statusRow) < strings.Index(text, hooksRow) {
		t.Fatalf("statusLine result should follow hooks result:\n%s", text)
	}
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

func TestDoctorServerReportsTokenDatabaseAndHealth(t *testing.T) {
	home := t.TempDir()
	tokens, err := auth.LoadOrInit(home)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, "chat.db"), nil, 0o600); err != nil {
		t.Fatal(err)
	}

	var out bytes.Buffer
	execDoctorTest(config.Runtime{HomeDir: home, Port: 12345}, install.Paths{}, func(dir string, port int) healthCheckResult {
		if dir != home || port != 12345 {
			t.Fatalf("health check used %q:%d, want %q:12345", dir, port, home)
		}
		return healthCheckResult{Reachable: true, Proven: true, Version: "test", Sessions: 2}
	}, &out)
	for _, want := range []string{"Token:  ok (0600)", "DB:     chat.db present", "Server: ok (test, sessions=2"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("doctor output missing %q:\n%s", want, &out)
		}
	}
	if strings.Contains(out.String(), tokens.OfficeToken) || strings.Contains(out.String(), "Client:") {
		t.Error("server doctor printed credential or client diagnostics")
	}
}

func TestDoctorClientChecksSignedConnectionAndCompanion(t *testing.T) {
	for _, tc := range []struct {
		name, response string
		status         int
		want           []string
	}{
		{"online", `{"online":true}`, http.StatusOK, []string{"Office connection: signed check ok", "Companion: online"}},
		{"offline", `{"online":false}`, http.StatusOK, []string{"Office connection: signed check ok", "Companion: offline"}},
		{"rejected", "", http.StatusUnauthorized, []string{"Office connection: signed check failed (HTTP 401)"}},
		{"unexpected response", `{}`, http.StatusOK, []string{"Office connection: unexpected companion status response"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const key = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
			office := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet || r.URL.RequestURI() != "/companion/status" {
					t.Errorf("unexpected request: %s %s", r.Method, r.URL.RequestURI())
					w.WriteHeader(http.StatusNotFound)
					return
				}
				ts := r.Header.Get("X-Office-Timestamp")
				sig := hook.SignBytes(key, r.Method, r.URL.RequestURI(), ts, nil)
				if ts == "" || r.Header.Get("X-Office-Signature") != sig {
					t.Error("request was not signed with the client key")
					w.WriteHeader(http.StatusUnauthorized)
					return
				}
				w.WriteHeader(tc.status)
				_, _ = io.WriteString(w, tc.response)
			}))
			defer office.Close()

			home := t.TempDir()
			if err := auth.WriteClientConfig(home, auth.ClientConfig{Name: "test-client", URL: office.URL, Key: key}); err != nil {
				t.Fatal(err)
			}
			var out bytes.Buffer
			execDoctorTest(config.Runtime{HomeDir: home, Port: 1}, install.Paths{}, func(string, int) healthCheckResult {
				t.Fatal("client doctor called the server health check")
				return healthCheckResult{}
			}, &out)
			want := append([]string{"Client: test-client (" + office.URL + ")", "Client key: present", "0600"}, tc.want...)
			for _, line := range want {
				if !strings.Contains(out.String(), line) {
					t.Errorf("doctor output missing %q:\n%s", line, &out)
				}
			}
			for _, unexpected := range []string{key, "Token:", "DB:", "Server:", "HMAC proof FAILED"} {
				if strings.Contains(out.String(), unexpected) {
					t.Error("client doctor printed a credential or server diagnostics")
				}
			}
		})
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

func TestShouldWaitForAgyModelsOnlyForInstalledAgyListOrConcreteModel(t *testing.T) {
	tests := []struct {
		name            string
		parsed          hire.CLIOptions
		available, want bool
	}{
		{name: "list waits when agy is installed", parsed: hire.CLIOptions{List: true}, available: true, want: true},
		{name: "list skips wait when agy is absent", parsed: hire.CLIOptions{List: true}, want: false},
		{name: "concrete agy model waits", parsed: hire.CLIOptions{Agent: "agy", Model: "gemini-helium"}, available: true, want: true},
		{name: "agy default does not wait", parsed: hire.CLIOptions{Agent: "agy", Model: "default"}, available: true, want: false},
		{name: "other agent does not wait", parsed: hire.CLIOptions{Agent: "claude", Model: "specific"}, available: true, want: false},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := shouldWaitForAgyModels(test.parsed, test.available); got != test.want {
				t.Fatalf("shouldWaitForAgyModels=%t, want %t", got, test.want)
			}
		})
	}
}

func TestPrepareWorklaneCatalogBeforeSessionRestore(t *testing.T) {
	office := state.NewOffice(120, nil, nil, nil)
	catalog := zentty.NewWorklaneCatalog(t.TempDir(), func(string) (string, error) { return "", errors.New("no CLI") })
	restored := false
	prepareWorklaneCatalog(context.Background(), office, catalog, func() {
		restored = true
		if office.WorklaneFor == nil {
			t.Fatal("worklane lookup was not installed before restoring sessions")
		}
		if _, errText := office.IngestEvent(map[string]any{"type": "session_turn_end", "sessionId": "restored-session"}); errText != "" {
			t.Fatal(errText)
		}
	})
	if !restored {
		t.Fatal("session restore did not run")
	}
	if len(office.SessionsList(false)) != 1 {
		t.Fatalf("restored sessions = %#v", office.SessionsList(false))
	}
}

func TestInteractionErrorPayloadIncludesFullPaneID(t *testing.T) {
	fullID := "pn_01234567-89ab-cdef-0123-456789abcdef"
	payload := interactionErrorPayload(&hire.PaneResolutionError{Reason: "pane-id-incomplete", FullPaneID: fullID})
	if payload["reason"] != "pane-id-incomplete" || payload["paneId"] != fullID {
		t.Fatalf("incomplete pane error payload=%#v", payload)
	}
}
