package transcript

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestLastAgyReplyUsesLatestUserTurn(t *testing.T) {
	home := t.TempDir()
	path := writeAgyReplyFixture(t, home, `{"type":"USER_INPUT","content":"old prompt"}`+"\n"+
		`{"type":"PLANNER_RESPONSE","content":"old reply"}`+"\n"+
		`{"type":"USER_INPUT","content":"current prompt"}`+"\n"+
		`{"type":"PLANNER_RESPONSE","content":"current reply"}`+"\n"+
		`{"type":"PLANNER_RESPONSE","content":"  final current reply  "}`+"\n")
	if got := LastAgyReply(path, home); got != "final current reply" {
		t.Fatalf("last AGY reply = %q, want latest current-turn reply", got)
	}
}

func TestLastAgyReplyAcceptsTranscriptFull(t *testing.T) {
	home := t.TempDir()
	path := writeAgyReplyFixtureNamed(t, home, "transcript_full.jsonl", `{"type":"USER_INPUT","content":"prompt"}`+"\n"+
		`{"type":"PLANNER_RESPONSE","content":"reply"}`+"\n")
	if got := LastAgyReply(path, home); got != "reply" {
		t.Fatalf("transcript_full.jsonl reply = %q, want reply", got)
	}
}

func TestAgyTurnStateUsesFinalValidatedTranscriptRow(t *testing.T) {
	home := t.TempDir()
	now := time.Now().UTC()
	for _, tc := range []struct {
		name    string
		rows    string
		age     time.Duration
		answer  time.Duration
		want    string
		wantRep string
	}{
		{name: "planner response done completes", rows: `{"type":"USER_INPUT","content":"task"}` + "\n" + `{"type":"PLANNER_RESPONSE","status":"DONE","content":"ready"}` + "\n", age: time.Second, answer: 2 * time.Second, want: "idle", wantRep: "ready"},
		{name: "tool call is running", rows: `{"type":"USER_INPUT","content":"task"}` + "\n" + `{"type":"PLANNER_RESPONSE","status":"DONE","content":"working","tool_calls":[{"name":"Read"}]}` + "\n", age: time.Second, answer: 2 * time.Second, want: "running", wantRep: "working"},
		{name: "user input is running", rows: `{"type":"USER_INPUT","content":"continue"}` + "\n", age: time.Second, answer: 2 * time.Second, want: "running"},
		{name: "stale completion is running", rows: `{"type":"USER_INPUT","content":"task"}` + "\n" + `{"type":"PLANNER_RESPONSE","status":"DONE","content":"old reply"}` + "\n", age: 3 * time.Second, answer: time.Second, want: "running"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := writeAgyReplyFixture(t, home, tc.rows)
			modified := now.Add(-tc.age)
			if err := os.Chtimes(path, modified, modified); err != nil {
				t.Fatal(err)
			}
			state, reply, ok := AgyTurnState(path, home, now.Add(-tc.answer))
			if !ok || state != tc.want || reply != tc.wantRep {
				t.Fatalf("snapshot=(%q,%q,%t), want (%q,%q,true)", state, reply, ok, tc.want, tc.wantRep)
			}
		})
	}
}

func TestAgyTurnStateUsesRealCompletionAndCancellationStatuses(t *testing.T) {
	home := t.TempDir()
	now := time.Now().UTC()
	oldCreatedAt := now.Add(-6 * time.Second).Format(time.RFC3339Nano)
	recentCreatedAt := now.Add(-time.Second).Format(time.RFC3339Nano)
	for _, tc := range []struct {
		name  string
		row   string
		want  string
		known bool
	}{
		{name: "empty done is idle after five seconds", row: `{"type":"PLANNER_RESPONSE","status":"DONE","created_at":"` + oldCreatedAt + `","content":""}`, want: "idle", known: true},
		{name: "empty done remains running before five seconds", row: `{"type":"PLANNER_RESPONSE","status":"DONE","created_at":"` + recentCreatedAt + `","content":""}`, want: "running", known: true},
		{name: "canceled status is idle", row: `{"type":"TOOL_RESULT","status":"CANCELED","created_at":"` + recentCreatedAt + `","content":""}`, want: "idle", known: true},
		{name: "error message is unknown", row: `{"type":"ERROR_MESSAGE","status":"DONE","created_at":"` + recentCreatedAt + `","content":"retry"}`, want: "", known: false},
		{name: "done is a status not a type", row: `{"type":"DONE","created_at":"` + recentCreatedAt + `","content":"finished"}`, want: "running", known: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := writeAgyReplyFixture(t, home, tc.row+"\n")
			state, _, known := AgyTurnState(path, home, time.Time{})
			if known != tc.known || state != tc.want {
				t.Fatalf("state=(%q,%t), want (%q,%t)", state, known, tc.want, tc.known)
			}
		})
	}
}

func TestAgyTurnStateTracksBackgroundTasksByID(t *testing.T) {
	home := t.TempDir()
	now := time.Now().UTC()
	started := now.Add(-time.Second).Format(time.RFC3339Nano)
	finished := now.Add(-500 * time.Millisecond).Format(time.RFC3339Nano)
	start := func(id, at string) string {
		return `{"step_index":52,"source":"MODEL","type":"GENERIC","status":"RUNNING","created_at":"` + at + `","content":"Created At: …\nTool is running as a background task with task id: ` + id + `\nTask Description: … "}` + "\n"
	}
	finish := func(id, at string) string {
		return `{"step_index":54,"source":"SYSTEM","type":"SYSTEM_MESSAGE","status":"DONE","created_at":"` + at + `","content":"The following is a <SYSTEM_MESSAGE> … sender=` + id + ` priority=MESSAGE_PRIORITY_HIGH content=Task id \"` + id + `\" finished with result: …"}` + "\n"
	}
	cancel := func(id, at string) string {
		return `{"step_index":54,"source":"SYSTEM","type":"SYSTEM_MESSAGE","status":"DONE","created_at":"` + at + `","content":"The following is a <SYSTEM_MESSAGE> … sender=` + id + ` priority=MESSAGE_PRIORITY_HIGH content=Task id \"` + id + `\" was canceled with result: …"}` + "\n"
	}
	done := `{"step_index":53,"type":"PLANNER_RESPONSE","status":"DONE","content":"чекаю завершення."}` + "\n"
	nextDone := `{"step_index":55,"type":"PLANNER_RESPONSE","status":"DONE","content":"Готово."}` + "\n"

	for _, tc := range []struct {
		name string
		rows string
		want string
	}{
		{name: "turn ends while task is active", rows: start("task-a", started) + done, want: "running"},
		{name: "finished task and next turn ends", rows: start("task-a", started) + done + finish("task-a", finished) + nextDone, want: "idle"},
		{name: "one of two tasks remains active", rows: start("task-a", started) + start("task-b", started) + done + finish("task-a", finished) + nextDone, want: "running"},
		{name: "canceled task and next turn ends", rows: start("task-a", started) + done + cancel("task-a", finished) + nextDone, want: "idle"},
		{name: "task runs longer than five minutes", rows: start("task-a", now.Add(-56*time.Minute).Format(time.RFC3339Nano)) + done, want: "running"},
		{name: "abandoned task expires after one hour", rows: start("task-a", now.Add(-agyTaskMaxAge-time.Second).Format(time.RFC3339Nano)) + done, want: "idle"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := writeAgyReplyFixture(t, home, tc.rows)
			state, _, known := AgyTurnState(path, home, time.Time{})
			if !known || state != tc.want {
				t.Fatalf("state=(%q,%t), want (%q,true)", state, known, tc.want)
			}
		})
	}
}

func TestAgyTurnStateClosesTimerOnSystemSender(t *testing.T) {
	home := t.TempDir()
	now := time.Now().UTC()
	started := now.Add(-time.Second).Format(time.RFC3339Nano)
	finished := now.Format(time.RFC3339Nano)
	id := "conversation/task-1521"
	start := `{"type":"RUN_COMMAND","status":"RUNNING","created_at":"` + started + `","content":"Tool is running as a background task with task id: ` + id + `\nTask Description: Timer: 30s, Prompt: Check progress"}` + "\n"
	done := `{"type":"PLANNER_RESPONSE","status":"DONE","content":"Waiting for timer."}` + "\n"
	timer := `{"source":"SYSTEM","type":"SYSTEM_MESSAGE","status":"DONE","created_at":"` + finished + `","content":"The following is a <SYSTEM_MESSAGE> … sender=` + id + ` priority=MESSAGE_PRIORITY_HIGH content=Check progress"}` + "\n"
	path := writeAgyReplyFixture(t, home, start+done)
	if state, _, known := AgyTurnState(path, home, time.Time{}); !known || state != "running" {
		t.Fatalf("active timer snapshot=(%q,%t), want (running,true)", state, known)
	}
	if err := os.WriteFile(path, []byte(start+done+timer+done), 0o600); err != nil {
		t.Fatal(err)
	}
	if state, _, known := AgyTurnState(path, home, time.Time{}); !known || state != "idle" {
		t.Fatalf("completed timer snapshot=(%q,%t), want (idle,true)", state, known)
	}
}

func TestAgyTurnStateExpiresUnfiredTimersByTheirDuration(t *testing.T) {
	home := t.TempDir()
	now := time.Now().UTC()
	done := `{"type":"PLANNER_RESPONSE","status":"DONE","content":"Waiting for timer."}` + "\n"
	for _, tc := range []struct {
		name       string
		duration   string
		startedAgo time.Duration
		want       string
	}{
		{name: "10 second timer expired after two minutes", duration: "10s", startedAgo: 2 * time.Minute, want: "idle"},
		{name: "five minute timer remains active after one minute", duration: "5m", startedAgo: time.Minute, want: "running"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			started := now.Add(-tc.startedAgo).Format(time.RFC3339Nano)
			rows := `{"type":"GENERIC","status":"RUNNING","created_at":"` + started + `","content":"Tool is running as a background task with task id: conversation/timer-1\nTask Description: Timer: ` + tc.duration + `, Prompt: Check progress"}` + "\n" + done
			path := writeAgyReplyFixture(t, home, rows)
			state, _, known := AgyTurnState(path, home, time.Time{})
			if !known || state != tc.want {
				t.Fatalf("timer snapshot=(%q,%t), want (%q,true)", state, known, tc.want)
			}
		})
	}
}

func TestAgyTurnStateIgnoresTimerTextInCommandOutput(t *testing.T) {
	home := t.TempDir()
	started := time.Now().UTC().Add(-10 * time.Minute).Format(time.RFC3339Nano)
	rows := `{"type":"RUN_COMMAND","status":"RUNNING","created_at":"` + started + `","content":"Tool is running as a background task with task id: conversation/command-1\nTask Description: Run the build command\nCommand output: timer: 5s"}` + "\n" +
		`{"type":"PLANNER_RESPONSE","status":"DONE","content":"Waiting for command."}` + "\n"
	path := writeAgyReplyFixture(t, home, rows)
	state, _, known := AgyTurnState(path, home, time.Time{})
	if !known || state != "running" {
		t.Fatalf("command output timer snapshot=(%q,%t), want (running,true)", state, known)
	}
}

func TestAgyTurnStateFindsBackgroundStartBeyondDefaultTail(t *testing.T) {
	home := t.TempDir()
	started := time.Now().UTC().Format(time.RFC3339Nano)
	rows := `{"type":"GENERIC","status":"RUNNING","created_at":"` + started + `","content":"Tool is running as a background task with task id: task-wide"}` + "\n" +
		`{"type":"OTHER","content":"` + strings.Repeat("x", TailBytes+128) + `"}` + "\n" +
		`{"type":"PLANNER_RESPONSE","status":"DONE","content":"waiting"}` + "\n"
	path := writeAgyReplyFixture(t, home, rows)
	state, _, known := AgyTurnState(path, home, time.Time{})
	if !known || state != "running" {
		t.Fatalf("wide-tail snapshot=(%q,%t), want (running,true)", state, known)
	}
}

func TestAgyTurnStateAgesOutErrorMessagesAfterOneMinute(t *testing.T) {
	home := t.TempDir()
	now := time.Now().UTC()
	for _, tc := range []struct {
		name  string
		age   time.Duration
		want  string
		known bool
	}{
		{name: "recent error remains unknown", age: 30 * time.Second, known: false},
		{name: "old error becomes idle", age: 61 * time.Second, want: "idle", known: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			createdAt := now.Add(-tc.age).Format(time.RFC3339Nano)
			path := writeAgyReplyFixture(t, home, `{"type":"ERROR_MESSAGE","created_at":"`+createdAt+`","content":"retrying"}`+"\n")
			state, _, known := AgyTurnState(path, home, time.Time{})
			if known != tc.known || state != tc.want {
				t.Fatalf("state=(%q,%t), want (%q,%t)", state, known, tc.want, tc.known)
			}
		})
	}
}

func TestAgyTurnStateIgnoresFreshMtimeForOldCreatedAt(t *testing.T) {
	home := t.TempDir()
	now := time.Now().UTC()
	createdAt := now.Add(-3 * time.Second).Format(time.RFC3339Nano)
	path := writeAgyReplyFixture(t, home, `{"type":"USER_INPUT","content":"task"}`+"\n"+
		`{"type":"PLANNER_RESPONSE","status":"DONE","created_at":"`+createdAt+`","content":"old reply"}`+"\n"+
		`{"$set":{"lastUpdated":"fresh metadata"}}`+"\n")
	if err := os.Chtimes(path, now, now); err != nil {
		t.Fatal(err)
	}
	state, _, ok := AgyTurnState(path, home, now.Add(-time.Second))
	if !ok || state != "running" {
		t.Fatalf("old created_at plus fresh file mtime state=(%q,%t), want running", state, ok)
	}
}

func TestAgyTurnStateHandlesFastSameSecondAnswer(t *testing.T) {
	home := t.TempDir()
	answerAt := time.Date(2026, 12, 20, 8, 22, 12, 60_000_000, time.UTC)
	rows := `{"type":"USER_INPUT","created_at":"2026-12-20T08:22:12Z","content":"task"}` + "\n" +
		`{"type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-12-20T08:22:12Z","content":"finished"}` + "\n"
	path := writeAgyReplyFixture(t, home, rows)
	state, reply, known := AgyTurnState(path, home, answerAt)
	if !known || state != "idle" || reply != "finished" {
		t.Fatalf("same-second snapshot=(%q,%q,%t), want (idle,finished,true)", state, reply, known)
	}
}

func TestAgyTurnStateKeepsOldCompletionRunningWithoutNewUserInput(t *testing.T) {
	home := t.TempDir()
	answerAt := time.Date(2026, 12, 20, 8, 22, 12, 600_000_000, time.UTC)
	finishedAt := time.Date(2026, 12, 20, 8, 22, 10, 200_000_000, time.UTC)
	rows := `{"type":"PLANNER_RESPONSE","status":"DONE","created_at":"` + finishedAt.Format(time.RFC3339Nano) + `","content":"old reply"}` + "\n"
	path := writeAgyReplyFixture(t, home, rows)
	state, _, known := AgyTurnState(path, home, answerAt)
	if !known || state != "running" {
		t.Fatalf("stale completion=(%q,%t), want (running,true)", state, known)
	}
}

func TestAgyTurnStateLongTurnCanCompleteWhenUserInputIsOutsideTail(t *testing.T) {
	home := t.TempDir()
	answerAt := time.Date(2026, 12, 20, 8, 22, 12, 60_000_000, time.UTC)
	finishedAt := time.Date(2026, 12, 20, 8, 22, 30, 0, time.UTC)
	rows := `{"type":"USER_INPUT","created_at":"2026-12-20T08:22:12Z","content":"task"}` + "\n" +
		`{"type":"OTHER","content":"` + strings.Repeat("x", TailBytes+128) + `"}` + "\n" +
		`{"type":"PLANNER_RESPONSE","status":"DONE","created_at":"` + finishedAt.Format(time.RFC3339Nano) + `","content":"finished"}` + "\n"
	path := writeAgyReplyFixture(t, home, rows)
	state, _, known := AgyTurnState(path, home, answerAt)
	if !known || state != "idle" {
		t.Fatalf("long-turn snapshot=(%q,%t), want (idle,true)", state, known)
	}
}

func TestLastAgyReplyRejectsOtherJSONLName(t *testing.T) {
	home := t.TempDir()
	path := writeAgyReplyFixtureNamed(t, home, "other.jsonl", `{"type":"USER_INPUT","content":"prompt"}`+"\n"+
		`{"type":"PLANNER_RESPONSE","content":"reply"}`+"\n")
	if got := LastAgyReply(path, home); got != "" {
		t.Fatalf("other JSONL transcript reply = %q, want empty", got)
	}
}

func TestLastAgyReplyIgnoresPreviousTurn(t *testing.T) {
	home := t.TempDir()
	path := writeAgyReplyFixture(t, home, `{"type":"USER_INPUT","content":"old prompt"}`+"\n"+
		`{"type":"PLANNER_RESPONSE","content":"old reply"}`+"\n"+
		`{"type":"USER_INPUT","content":"current prompt"}`+"\n")
	if got := LastAgyReply(path, home); got != "" {
		t.Fatalf("stale AGY reply = %q, want empty", got)
	}
}

func TestLastAgyReplyFindsReplyWhenCurrentTurnStartsBeforeTail(t *testing.T) {
	home := t.TempDir()
	contents := `{"type":"USER_INPUT","content":"current prompt"}` + "\n" +
		`{"type":"OTHER","content":"` + strings.Repeat("x", TailBytes+128) + `"}` + "\n" +
		`{"type":"PLANNER_RESPONSE","content":"reply after long turn"}` + "\n"
	path := writeAgyReplyFixture(t, home, contents)
	if got := LastAgyReply(path, home); got != "reply after long turn" {
		t.Fatalf("long-turn AGY reply = %q, want reply from truncated tail", got)
	}
}

func TestLastAgyReplyLongTurnWithoutReplyInTailIsEmpty(t *testing.T) {
	home := t.TempDir()
	contents := `{"type":"USER_INPUT","content":"current prompt"}` + "\n" +
		`{"type":"OTHER","content":"` + strings.Repeat("x", TailBytes+128) + `"}` + "\n"
	path := writeAgyReplyFixture(t, home, contents)
	if got := LastAgyReply(path, home); got != "" {
		t.Fatalf("long-turn AGY reply without PLANNER_RESPONSE = %q, want empty", got)
	}
}

func TestWaitForAgyReplyFindsDelayedTranscriptEntry(t *testing.T) {
	home := t.TempDir()
	path := writeAgyReplyFixture(t, home, `{"type":"USER_INPUT","content":"current prompt"}`+"\n")
	go func() {
		time.Sleep(40 * time.Millisecond)
		f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
		if err == nil {
			_, _ = f.WriteString(`{"type":"PLANNER_RESPONSE","content":"late reply"}` + "\n")
			_ = f.Close()
		}
	}()
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if got := WaitForAgyReply(ctx, path, home, 10*time.Millisecond); got != "late reply" {
		t.Fatalf("waited AGY reply = %q, want delayed reply", got)
	}
}

func TestWaitForAgyReplyMissingFileTimesOutWithoutError(t *testing.T) {
	home := t.TempDir()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if got := WaitForAgyReply(ctx, filepath.Join(AgyCLITranscriptRoot(home), "missing", "transcript.jsonl"), home, time.Millisecond); got != "" {
		t.Fatalf("missing transcript reply = %q, want empty", got)
	}
}

func TestLastAgyReplyRejectsMissingOutsideAndSymlinkPaths(t *testing.T) {
	home := t.TempDir()
	root := AgyCLITranscriptRoot(home)
	if got := LastAgyReply(filepath.Join(root, "missing", "transcript.jsonl"), home); got != "" {
		t.Fatalf("missing transcript reply = %q, want empty", got)
	}

	outside := filepath.Join(t.TempDir(), "transcript.jsonl")
	if err := os.WriteFile(outside, []byte(`{"type":"USER_INPUT"}`+"\n"+`{"type":"PLANNER_RESPONSE","content":"outside"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := LastAgyReply(outside, home); got != "" {
		t.Fatalf("outside transcript reply = %q, want empty", got)
	}

	link := filepath.Join(root, "conversation", ".system_generated", "logs", "transcript.jsonl")
	if err := os.MkdirAll(filepath.Dir(link), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, link); err != nil {
		t.Fatal(err)
	}
	if got := LastAgyReply(link, home); got != "" {
		t.Fatalf("symlink transcript reply = %q, want empty", got)
	}

	actual := writeAgyReplyFixture(t, home, `{"type":"USER_INPUT"}`+"\n"+`{"type":"PLANNER_RESPONSE","content":"linked"}`)
	linkedDir := filepath.Join(root, "linked-directory")
	if err := os.Symlink(filepath.Dir(actual), linkedDir); err != nil {
		t.Fatal(err)
	}
	if got := LastAgyReply(filepath.Join(linkedDir, "transcript.jsonl"), home); got != "" {
		t.Fatalf("symlink-directory transcript reply = %q, want empty", got)
	}
}

func writeAgyReplyFixture(t *testing.T, home, contents string) string {
	return writeAgyReplyFixtureNamed(t, home, "transcript.jsonl", contents)
}

func writeAgyReplyFixtureNamed(t *testing.T, home, name, contents string) string {
	t.Helper()
	path := filepath.Join(AgyCLITranscriptRoot(home), "conversation", ".system_generated", "logs", name)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(contents), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}
