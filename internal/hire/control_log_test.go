package hire

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/alexpalyan/agent-office/internal/zentty"
)

const (
	testLogPane     = "pn_11111111-1111-1111-1111-111111111111"
	testLogWorklane = "wl_11111111-1111-1111-1111-111111111111"
	testLogToken    = "abcdef0123456789abcdef0123456789abcdef0123456789abcdef0123456789"
)

func readControlLogEntries(t *testing.T, homeDir string) []controlLogEntry {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(homeDir, "logs", "control.log"))
	if err != nil {
		t.Fatalf("read control.log: %v", err)
	}
	var entries []controlLogEntry
	for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		var e controlLogEntry
		if err := json.Unmarshal([]byte(line), &e); err != nil {
			t.Fatalf("unmarshal control.log line %q: %v", line, err)
		}
		entries = append(entries, e)
	}
	return entries
}

func TestControlLogPermissionsAndRotation(t *testing.T) {
	home := t.TempDir()
	writeControlLog(home, controlLogEntry{
		Proc:   "cli",
		Op:     "answer",
		Pane:   testLogPane,
		Result: "ok",
		Reason: "answered",
	})

	logsDir := filepath.Join(home, "logs")
	dirInfo, err := os.Stat(logsDir)
	if err != nil {
		t.Fatal(err)
	}
	if dirInfo.Mode().Perm() != 0o700 {
		t.Fatalf("logs dir mode = %o, want 700", dirInfo.Mode().Perm())
	}

	logPath := filepath.Join(logsDir, "control.log")
	fileInfo, err := os.Stat(logPath)
	if err != nil {
		t.Fatal(err)
	}
	if fileInfo.Mode().Perm() != 0o600 {
		t.Fatalf("control.log mode = %o, want 600", fileInfo.Mode().Perm())
	}

	backupPath := logPath + ".1"
	if err := os.WriteFile(backupPath, []byte("old-backup\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	oversized := strings.Repeat("x", controlLogMaxBytes+10) + "\n"
	if err := os.WriteFile(logPath, []byte(oversized), 0o600); err != nil {
		t.Fatal(err)
	}

	writeControlLog(home, controlLogEntry{
		Proc:   "server",
		Op:     "server-dismiss",
		Pane:   testLogPane,
		Result: "ok",
		Reason: "server-dismissed",
	})

	backupData, err := os.ReadFile(backupPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(backupData) != oversized {
		t.Fatalf("control.log.1 was not rotated from oversized log (len=%d)", len(backupData))
	}

	entries := readControlLogEntries(t, home)
	if len(entries) != 1 || entries[0].Reason != "server-dismissed" {
		t.Fatalf("rotated control.log entries = %#v", entries)
	}
	rotatedInfo, err := os.Stat(logPath)
	if err != nil || rotatedInfo.Mode().Perm() != 0o600 {
		t.Fatalf("rotated control.log stat=%v mode=%v", err, rotatedInfo)
	}
}

func TestControlLogConcurrentWritesAndSymlinkSafety(t *testing.T) {
	home := t.TempDir()
	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			writeControlLog(home, controlLogEntry{
				Proc:   "cli",
				Op:     "answer",
				Pane:   testLogPane,
				Result: "ok",
				Reason: fmt.Sprintf("concurrent-%d", i),
			})
		}(i)
	}
	wg.Wait()
	entries := readControlLogEntries(t, home)
	if len(entries) != 16 {
		t.Fatalf("concurrent entries = %d, want 16", len(entries))
	}

	symHome := t.TempDir()
	target := filepath.Join(symHome, "outside.log")
	if err := os.WriteFile(target, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(symHome, "logs"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(symHome, "logs", "control.log")); err != nil {
		t.Fatal(err)
	}
	writeControlLog(symHome, controlLogEntry{Proc: "cli", Op: "answer", Result: "ok", Reason: "ignored"})
	got, _ := os.ReadFile(target)
	if string(got) != "keep" {
		t.Fatalf("symlink target was modified: %q", string(got))
	}
}

func TestRunAnswerEmptyAgentStatusLogsEmptyFieldsAndReturnsAgentBusy(t *testing.T) {
	t.Setenv("ZENTTY_PANE_ID", "")
	t.Setenv("AGENT_OFFICE_HIRED", "")
	t.Setenv("ZENTTY_PANE_TOKEN", testLogToken)

	boot := time.Unix(1_700_000_000, 0).UTC()
	oldBoot := systemBootTime
	systemBootTime = func() (time.Time, error) { return boot, nil }
	t.Cleanup(func() { systemBootTime = oldBoot })

	home := t.TempDir()
	secretTranscript := filepath.Join(home, "secret-transcript-marker.jsonl")
	if err := writeHiredPaneForTest(t, home, testLogPane, hiredPaneRecord{
		Agent:          "codex",
		WorklaneID:     testLogWorklane,
		PID:            os.Getpid(),
		AgentPID:       os.Getpid(),
		BootTime:       boot,
		CreatedAt:      time.Now().UTC(),
		TranscriptPath: secretTranscript,
	}); err != nil {
		t.Fatal(err)
	}
	if err := writeTestPaneSource(home, zentty.PaneRecord{SessionID: "test-session-" + testLogPane, Tool: "codex", PaneID: testLogPane, WorklaneID: testLogWorklane, Token: testLogToken, Socket: "/tmp/zentty.sock", CLI: "/tmp/zentty"}); err != nil {
		t.Fatal(err)
	}

	dir := t.TempDir()
	cli := filepath.Join(dir, "zentty")
	screenFile := filepath.Join(dir, "screen")
	var screenLines []string
	for i := 1; i <= 15; i++ {
		screenLines = append(screenLines, fmt.Sprintf("history line %d %s", i, strings.Repeat("a", 220)))
	}
	screenLines = append(screenLines, "• Working (3s · esc to interrupt)", "› Ask Codex to do anything", "  GPT-5.6 · esc to interrupt")
	if err := os.WriteFile(screenFile, []byte(strings.Join(screenLines, "\n")), 0o600); err != nil {
		t.Fatal(err)
	}

	script := fmt.Sprintf(`#!/bin/sh
case "$1 $2" in
  "list --include-control-token") printf '[{"id":"%s","worklaneID":"%s","controlToken":"%s","agentTool":"","agentStatus":""}]\n' ;;
  "list --json") printf '[{"id":"%s","worklaneID":"%s"}]\n' ;;
  "pane read") cat %q ;;
  *) exit 0 ;;
esac
`, testLogPane, testLogWorklane, testLogToken, testLogPane, testLogWorklane, screenFile)
	if err := os.WriteFile(cli, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}

	secretAnswer := "SECRET_ANSWER_PAYLOAD_DO_NOT_LOG"
	_, err := RunAnswer(context.Background(), cli, "/tmp/zentty.sock", testLogWorklane, testLogPane, "", "", 0, secretAnswer, false, false, home)
	if err == nil || err.Error() != "agent-busy" {
		t.Fatalf("RunAnswer err=%v, want agent-busy", err)
	}

	rawBytes, readErr := os.ReadFile(filepath.Join(home, "logs", "control.log"))
	if readErr != nil {
		t.Fatal(readErr)
	}
	raw := string(rawBytes)
	if !strings.Contains(raw, `"agentStatus":""`) || !strings.Contains(raw, `"agentTool":""`) {
		t.Fatalf("empty agentTool/agentStatus must not be omitted: %s", raw)
	}
	if strings.Contains(raw, testLogToken) || strings.Contains(raw, secretAnswer) || strings.Contains(raw, secretTranscript) {
		t.Fatalf("secret leaked into control.log: %s", raw)
	}

	entries := readControlLogEntries(t, home)
	if len(entries) != 1 {
		t.Fatalf("entries len = %d, want 1", len(entries))
	}
	e := entries[0]
	if e.Proc != "cli" || e.Op != "answer" || e.Result != "agent-busy" || e.Reason != "status-not-idle" {
		t.Fatalf("entry = %#v", e)
	}
	if e.Agent != "codex" || e.AgentTool == nil || *e.AgentTool != "" || e.AgentStatus == nil || *e.AgentStatus != "" {
		t.Fatalf("agent fields = %#v", e)
	}
	if e.HiredRecord == nil || !*e.HiredRecord || e.AgentPID == nil || *e.AgentPID != os.Getpid() || e.AgentAlive == nil || !*e.AgentAlive {
		t.Fatalf("hired/process fields = %#v", e)
	}
	if e.Menu == nil || *e.Menu || e.Composer == nil || !*e.Composer || e.Working == nil || !*e.Working || e.ComposerNotEmpty == nil || *e.ComposerNotEmpty {
		t.Fatalf("screen flags = %#v", e)
	}
	if len(e.ScreenTail) != 12 {
		t.Fatalf("screenTail len = %d, want 12", len(e.ScreenTail))
	}
	for _, line := range e.ScreenTail {
		if len([]rune(line)) > controlLogMaxLineRunes {
			t.Fatalf("screenTail line exceeded %d runes: %d", controlLogMaxLineRunes, len([]rune(line)))
		}
	}
}

func TestRunAnswerZenttyRefusedAndSuccessScrubsSecrets(t *testing.T) {
	t.Setenv("ZENTTY_PANE_ID", "")
	t.Setenv("AGENT_OFFICE_HIRED", "")
	t.Setenv("ZENTTY_PANE_TOKEN", testLogToken)

	home := t.TempDir()
	boot := time.Unix(1_700_000_000, 0).UTC()
	oldBoot := systemBootTime
	systemBootTime = func() (time.Time, error) { return boot, nil }
	t.Cleanup(func() { systemBootTime = oldBoot })
	if err := writeHiredPaneForTest(t, home, testLogPane, hiredPaneRecord{Agent: "claude", WorklaneID: testLogWorklane, PID: os.Getpid(), AgentPID: os.Getpid(), BootTime: boot, CreatedAt: time.Now().UTC()}); err != nil {
		t.Fatal(err)
	}
	if err := writeTestPaneSource(home, zentty.PaneRecord{SessionID: "test-session-" + testLogPane, Tool: "claude", PaneID: testLogPane, WorklaneID: testLogWorklane, Token: testLogToken, Socket: "/tmp/zentty.sock", CLI: "/tmp/zentty"}); err != nil {
		t.Fatal(err)
	}
	// Plant an auth-token in office home to ensure nothing reads or logs it.
	secretAuthToken := "AUTH_TOKEN_SUPER_SECRET_999"
	if err := os.WriteFile(filepath.Join(home, "auth-token"), []byte(secretAuthToken), 0o600); err != nil {
		t.Fatal(err)
	}

	dir := t.TempDir()
	cli := filepath.Join(dir, "zentty")
	longErrOutput := "pane refused mid-turn: " + strings.Repeat("Z", 3000) + " token=" + testLogToken
	errFile := filepath.Join(dir, "err.txt")
	if err := os.WriteFile(errFile, []byte(longErrOutput), 0o600); err != nil {
		t.Fatal(err)
	}
	script := fmt.Sprintf(`#!/bin/sh
case "$1 $2" in
  "list --include-control-token") printf '[{"id":"%s","worklaneID":"%s","controlToken":"%s","agentTool":"Claude","agentStatus":"idle"}]\n' ;;
  "pane read") printf 'Claude ready\n' ;;
  "pane send") cat %q >&2; exit 3 ;;
  *) exit 0 ;;
esac
`, testLogPane, testLogWorklane, testLogToken, errFile)
	if err := os.WriteFile(cli, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}

	secretPrompt := "SECRET_USER_ANSWER_TEXT_XYZ"
	_, err := RunAnswer(context.Background(), cli, "/tmp/zentty.sock", testLogWorklane, testLogPane, "", "", 0, secretPrompt, false, false, home)
	if err == nil || err.Error() != "agent-busy" {
		t.Fatalf("RunAnswer err=%v, want agent-busy", err)
	}

	rawBytes, readErr := os.ReadFile(filepath.Join(home, "logs", "control.log"))
	if readErr != nil {
		t.Fatal(readErr)
	}
	raw := string(rawBytes)
	if strings.Contains(raw, testLogToken) || strings.Contains(raw, secretPrompt) || strings.Contains(raw, secretAuthToken) {
		t.Fatalf("secrets leaked into control.log: %s", raw)
	}
	if !strings.Contains(raw, `"--pane-token","***"`) {
		t.Fatalf("expected redacted --pane-token in args: %s", raw)
	}

	entries := readControlLogEntries(t, home)
	if len(entries) != 2 {
		t.Fatalf("entries len = %d, want 2 (runTarget + RunAnswer), got %#v", len(entries), entries)
	}
	rt := entries[0]
	if rt.Reason != "zentty-refused" || rt.Result != "agent-busy" {
		t.Fatalf("runTarget entry = %#v", rt)
	}
	if rt.ZenttyExitCode == nil || *rt.ZenttyExitCode != 3 {
		t.Fatalf("zenttyExitCode = %v, want 3", rt.ZenttyExitCode)
	}
	if rt.TextLen == nil || *rt.TextLen != len(secretPrompt) {
		t.Fatalf("textLen = %v, want %d", rt.TextLen, len(secretPrompt))
	}
	if rt.ZenttyOutput == nil || len(*rt.ZenttyOutput) > controlLogMaxOutputBytes || !strings.Contains(*rt.ZenttyOutput, "mid-turn") {
		t.Fatalf("zenttyOutput invalid: len=%d", len(*rt.ZenttyOutput))
	}
	if entries[1].Reason != "send-text-busy" || entries[1].Result != "agent-busy" {
		t.Fatalf("RunAnswer completion entry = %#v", entries[1])
	}

	// Verify success path emits short record without screenTail.
	okHome := t.TempDir()
	okCLI := filepath.Join(dir, "zentty-ok")
	statusFile := filepath.Join(dir, "status")
	_ = os.WriteFile(statusFile, []byte("idle"), 0o600)
	okScript := fmt.Sprintf(`#!/bin/sh
case "$1 $2" in
  "list --include-control-token") printf '[{"id":"%s","worklaneID":"%s","controlToken":"%s","agentTool":"Claude","agentStatus":"%%s"}]\n' "$(cat %q)" ;;
  "pane read") printf 'Claude ready\n' ;;
  "pane send") printf 'running' > %q ;;
  *) exit 0 ;;
esac
`, testLogPane, testLogWorklane, testLogToken, statusFile, statusFile)
	if err := os.WriteFile(okCLI, []byte(okScript), 0o700); err != nil {
		t.Fatal(err)
	}
	res, err := RunAnswer(context.Background(), okCLI, "/tmp/zentty.sock", testLogWorklane, testLogPane, "", "", 0, "hello", false, false, okHome)
	if err != nil || res.Status != "answered" {
		t.Fatalf("RunAnswer success=%#v err=%v", res, err)
	}
	okEntries := readControlLogEntries(t, okHome)
	if len(okEntries) != 1 || okEntries[0].Result != "ok" || okEntries[0].Reason != "answered" || len(okEntries[0].ScreenTail) != 0 {
		t.Fatalf("success entry = %#v", okEntries)
	}
}

func TestDismissSessionLogsZenttyOutputOnBusyAndSuccess(t *testing.T) {
	t.Setenv("ZENTTY_PANE_ID", "")
	t.Setenv("AGENT_OFFICE_HIRED", "")
	oldBoot := systemBootTime
	boot := time.Unix(1_700_000_000, 0).UTC()
	systemBootTime = func() (time.Time, error) { return boot, nil }
	t.Cleanup(func() { systemBootTime = oldBoot })
	oldAgentGrace, oldTermGrace := dismissAgentGracePeriod, dismissTermGracePeriod
	dismissAgentGracePeriod, dismissTermGracePeriod = 50*time.Millisecond, time.Second
	t.Cleanup(func() { dismissAgentGracePeriod, dismissTermGracePeriod = oldAgentGrace, oldTermGrace })
	home := t.TempDir()
	sessionID := "claude-session-secret-id"
	dir := t.TempDir()
	cli := filepath.Join(dir, "zentty")
	child := exec.Command("/bin/sleep", "30")
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	childDone := make(chan error, 1)
	go func() { childDone <- child.Wait() }()
	t.Cleanup(func() {
		_ = child.Process.Kill()
		select {
		case <-childDone:
		case <-time.After(time.Second):
		}
	})
	transcriptPath := filepath.Join(home, "session.jsonl")
	if err := os.WriteFile(transcriptPath, []byte(`{"type":"assistant","message":{"stop_reason":"end_turn","content":[{"type":"text","text":"done"}]}}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	secretSocket := filepath.Join(dir, "secret-dir", "zentty.sock")
	script := fmt.Sprintf(`#!/bin/sh
case "$1 $2" in
  "list --include-control-token") printf '[{"id":"%s","worklaneID":"%s","controlToken":"%s","agentTool":"","agentStatus":""}]\n' ;;
  "list --json") printf '[{"id":"%s","worklaneID":"%s"}]\n' ;;
  "pane read") printf 'Claude ready\n' ;;
  "pane send") echo 'cannot send while stale agent is busy' >&2; exit 2 ;;
  *) exit 0 ;;
esac
`, testLogPane, testLogWorklane, testLogToken, testLogPane, testLogWorklane)
	if err := os.WriteFile(cli, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, targetErr := readTarget(context.Background(), cli, secretSocket, testLogWorklane, testLogPane); targetErr != nil && targetErr.Error() != "no-agent" {
		t.Fatalf("fake Zentty target preflight failed: %v\n%s", targetErr, script)
	}
	if err := writeTestPaneSource(home, zentty.PaneRecord{
		SessionID:  sessionID,
		Tool:       "claude",
		PaneID:     testLogPane,
		Token:      testLogToken,
		Socket:     secretSocket,
		WorklaneID: testLogWorklane,
		CLI:        cli,
	}); err != nil {
		t.Fatal(err)
	}
	if err := writeHiredPaneForTest(t, home, testLogPane, hiredPaneRecord{Agent: "claude", WorklaneID: testLogWorklane, PID: os.Getpid(), AgentPID: child.Process.Pid, BootTime: boot, CreatedAt: time.Now().UTC(), TranscriptPath: transcriptPath}); err != nil {
		t.Fatal(err)
	}
	svc := NewService(home, "/bin/agent-office", 3434, Dependencies{
		LookPath: func(string) (string, error) { return cli, nil },
		Now:      time.Now,
	})
	err := svc.DismissSession(context.Background(), sessionID)
	if err != nil {
		t.Fatalf("DismissSession err=%v", err)
	}
	select {
	case <-childDone:
	case <-time.After(2 * time.Second):
		t.Fatal("server dismiss did not signal the hired agent")
	}

	rawBytes, readErr := os.ReadFile(filepath.Join(home, "logs", "control.log"))
	if readErr != nil {
		t.Fatal(readErr)
	}
	raw := string(rawBytes)
	if strings.Contains(raw, testLogToken) || strings.Contains(raw, sessionID) || strings.Contains(raw, secretSocket) || strings.Contains(raw, `"/exit"`) {
		t.Fatalf("panes/ secret leaked into control.log: %s", raw)
	}

	entries := readControlLogEntries(t, home)
	if len(entries) < 2 {
		t.Fatalf("entries len = %d, want command and dismissal records", len(entries))
	}
	for _, e := range entries {
		if e.Proc != "server" || e.Op != "server-dismiss" {
			t.Fatalf("server dismiss log = %#v", e)
		}
	}
	last := entries[len(entries)-1]
	if last.Result != "ok" || last.Reason != "server-dismissed" || last.StateSource != "transcript" {
		t.Fatalf("final server dismiss entry = %#v", last)
	}
}

func TestRunAnswerGeminiBusyAndComposerReasons(t *testing.T) {
	t.Setenv("ZENTTY_PANE_ID", "")
	t.Setenv("AGENT_OFFICE_HIRED", "")
	for _, tc := range []struct {
		name       string
		screen     string
		wantErr    string
		wantReason string
	}{
		{
			name:       "gemini busy spinner",
			screen:     "⠋ Thinking...\nworkspace /work branch main sandbox default /model",
			wantErr:    "agent-busy",
			wantReason: "gemini-busy",
		},
		{
			name:       "gemini composer when option number requested",
			screen:     "> draft prompt\nworkspace /work branch main sandbox default /model",
			wantErr:    "agent-busy",
			wantReason: "gemini-composer",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			cli := fakeTargetScreenCLI(t, tc.screen, "Gemini", "idle")
			_, err := RunAnswer(context.Background(), cli, "/tmp/zentty.sock", testLogWorklane, testLogPane, "gemini", "", 1, "", true, false, home)
			if err == nil || err.Error() != tc.wantErr {
				t.Fatalf("RunAnswer err=%v, want %s", err, tc.wantErr)
			}
			entries := readControlLogEntries(t, home)
			if len(entries) != 1 || entries[0].Reason != tc.wantReason || entries[0].Result != tc.wantErr {
				t.Fatalf("entries = %#v, want reason=%s", entries, tc.wantReason)
			}
		})
	}
}

func TestRunDismissAndRunWaitControlLog(t *testing.T) {
	t.Setenv("ZENTTY_PANE_ID", "")
	t.Setenv("AGENT_OFFICE_HIRED", "")
	boot := time.Unix(1_700_000_000, 0).UTC()
	oldBoot := systemBootTime
	systemBootTime = func() (time.Time, error) { return boot, nil }
	t.Cleanup(func() { systemBootTime = oldBoot })

	home := t.TempDir()
	child := exec.Command("/bin/sleep", "30")
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	childDone := make(chan error, 1)
	go func() { childDone <- child.Wait() }()
	t.Cleanup(func() {
		_ = child.Process.Kill()
		select {
		case <-childDone:
		case <-time.After(time.Second):
		}
	})
	if err := writeHiredPaneForTest(t, home, testLogPane, hiredPaneRecord{
		Agent:      "codex",
		WorklaneID: testLogWorklane,
		PID:        os.Getpid(),
		AgentPID:   child.Process.Pid,
		BootTime:   boot,
		CreatedAt:  time.Now().UTC(),
	}); err != nil {
		t.Fatal(err)
	}

	dir := t.TempDir()
	cli := filepath.Join(dir, "zentty")
	script := fmt.Sprintf(`#!/bin/sh
case "$1 $2" in
  "list --include-control-token") printf '[{"id":"%s","worklaneID":"%s","controlToken":"%s","agentTool":"Codex","agentStatus":"running"}]\n' ;;
  "list --json") printf '[{"id":"%s","worklaneID":"%s"}]\n' ;;
  "pane read") printf '• Working (3s · esc to interrupt)\n› Ask Codex to do anything\n  GPT-5.6\n' ;;
  *) exit 0 ;;
esac
`, testLogPane, testLogWorklane, testLogToken, testLogPane, testLogWorklane)
	if err := os.WriteFile(cli, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}

	err := RunDismiss(context.Background(), cli, "/tmp/zentty.sock", testLogWorklane, testLogPane, home)
	if err != nil {
		t.Fatalf("RunDismiss err=%v", err)
	}
	select {
	case <-childDone:
	case <-time.After(2 * time.Second):
		t.Fatal("dismiss did not signal hired child")
	}
	entries := readControlLogEntries(t, home)
	if len(entries) != 1 || entries[len(entries)-1].Op != "dismiss" || entries[len(entries)-1].Result != "ok" {
		t.Fatalf("RunDismiss busy entries = %#v", entries)
	}
	if entries[len(entries)-1].Reason != "dismissed-sigterm-after-busy" {
		t.Fatalf("expected SIGTERM fallback log: %#v", entries[len(entries)-1])
	}

	waitHome := t.TempDir()
	waitCLI := fakeWaitCLI(t, filepath.Join(dir, "wait-calls"), fmt.Sprintf(`{"id":"%s","worklaneID":"%s","controlToken":"%s","agentTool":"Codex","agentStatus":"idle"}`, testLogPane, testLogWorklane, testLogToken))
	if err := RunWait(context.Background(), waitCLI, "/tmp/zentty.sock", testLogWorklane, testLogPane, 40, time.Second, func(WaitResult) error { return nil }, waitHome); err != nil {
		t.Fatalf("RunWait err=%v", err)
	}
	waitEntries := readControlLogEntries(t, waitHome)
	if len(waitEntries) != 1 || waitEntries[0].Op != "wait" || waitEntries[0].Result != "ok" || waitEntries[0].Reason != "wait-event-idle" {
		t.Fatalf("RunWait entries = %#v", waitEntries)
	}
}

var testPaneRows = map[string]zentty.PaneRecord{}

func writeTestPaneSource(home string, p zentty.PaneRecord) error {
	if testPaneRows == nil {
		testPaneRows = map[string]zentty.PaneRecord{}
	}
	zentty.SetPaneSource(&zentty.PaneSource{Get: func(id string) (zentty.PaneRecord, bool, error) { v, ok := testPaneRows[id]; return v, ok, nil }, List: func() ([]zentty.PaneRecord, error) {
		out := []zentty.PaneRecord{}
		for _, v := range testPaneRows {
			out = append(out, v)
		}
		return out, nil
	}, Put: func(v zentty.PaneRecord) error { testPaneRows[v.SessionID] = v; return nil }, Delete: func(id string) error { delete(testPaneRows, id); return nil }})
	return zentty.WritePane(home, p)
}
