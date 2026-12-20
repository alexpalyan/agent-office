package state

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/alexpalyan/agent-office/internal/agy"
	"github.com/alexpalyan/agent-office/internal/chat"
	"github.com/alexpalyan/agent-office/internal/transcript"
)

func TestScreenMenuSetsAndClearsNeedsYou(t *testing.T) {
	var count int
	o := NewOffice(120, nil, nil, func(any) { count++ })
	if _, msg := o.IngestEvent(map[string]any{"type": "session_started", "sessionId": "codex:screen-menu", "client": "codex"}); msg != "" {
		t.Fatal(msg)
	}
	o.SetScreenMenu("codex:screen-menu", &ScreenMenu{Kind: "permission-menu", Question: "Run command?", Options: []ScreenMenuOption{{Key: "1", Label: "Yes"}}})
	sess := o.SessionsList(false)[0]
	if sess.Main.State != "needs-you" || sess.Main.NeedsYou == nil || sess.Main.NeedsYou.ScreenMenu == nil {
		t.Fatalf("menu state = %+v", sess.Main)
	}
	n := count
	o.SetScreenMenu("codex:screen-menu", nil)
	sess = o.SessionsList(false)[0]
	if sess.Main.State != "idle" || sess.Main.NeedsYou != nil || count != n+1 {
		t.Fatalf("cleared state = %+v broadcasts=%d", sess.Main, count)
	}
}

func TestUpdateAgyLastReplyBroadcastsMainAndRejectsStaleTurn(t *testing.T) {
	var broadcasts []any
	o := NewOffice(120, nil, nil, func(event any) { broadcasts = append(broadcasts, event) })
	path := filepath.Join(t.TempDir(), "transcript.jsonl")
	if _, msg := o.IngestEvent(map[string]any{
		"type": "session_started", "sessionId": "antigravity:reply-test", "client": "antigravity", "transcriptPath": path,
	}); msg != "" {
		t.Fatal(msg)
	}
	if _, msg := o.IngestEvent(map[string]any{"type": "session_turn_end", "sessionId": "antigravity:reply-test"}); msg != "" {
		t.Fatal(msg)
	}
	turnEndAt := o.SessionTurnEndAt("antigravity:reply-test")
	if !o.UpdateAgyLastReply("antigravity:reply-test", path, "transcript reply", turnEndAt) {
		t.Fatal("delayed AGY reply was not applied")
	}
	sessions := o.SessionsList(true)
	if len(sessions) != 1 || sessions[0].Main.LastReply != "transcript reply" {
		t.Fatalf("session main after reply = %+v", sessions)
	}
	last, ok := broadcasts[len(broadcasts)-1].(map[string]any)
	if !ok || last["type"] != "session_main" {
		t.Fatalf("last broadcast = %#v, want session_main", broadcasts[len(broadcasts)-1])
	}
	if _, msg := o.IngestEvent(map[string]any{"type": "session_prompt", "sessionId": "antigravity:reply-test", "text": "next"}); msg != "" {
		t.Fatal(msg)
	}
	if o.UpdateAgyLastReply("antigravity:reply-test", path, "stale reply", turnEndAt) {
		t.Fatal("reply from an earlier turn updated the session")
	}
}

func TestOfficeHiredSessionMetadataIsTrustedOnly(t *testing.T) {
	o := NewOffice(120, nil, nil, nil)
	if _, msg := o.IngestEvent(map[string]any{"type": "session_started", "sessionId": "hired-session"}); msg != "" {
		t.Fatal(msg)
	}
	o.SetOfficeHiredSessions(map[string]bool{"hired-session": true})
	if got := o.SessionsListFor(false, true)[0].OfficeHired; !got {
		t.Fatal("trusted session list omitted officeHired")
	}
	if got := o.SessionsListFor(true, false)[0].OfficeHired; got {
		t.Fatal("untrusted session list exposed officeHired")
	}
	snapshot := o.BuildSnapshot(false, "")
	if got := RedactForReadOnly(snapshot).(map[string]any)["sessions"].([]any)[0].(map[string]any); got["officeHired"] != nil {
		t.Fatal("read-only snapshot exposed officeHired")
	}
}

func TestSessionWorklaneIDsFollowLiveAssociation(t *testing.T) {
	o := NewOffice(120, nil, nil, nil)
	_, errText := o.IngestEvent(map[string]any{"type": "session_started", "sessionId": "local-session"})
	if errText != "" {
		t.Fatal(errText)
	}
	_, errText = o.IngestEvent(map[string]any{"type": "session_started", "sessionId": "remote-session", "origin": "companion"})
	if errText != "" {
		t.Fatal(errText)
	}
	o.SetSessionWorklaneIDs(map[string]string{"local-session": "wl_01234567-89ab-cdef-0123-456789abcdef", "remote-session": "wl_11234567-89ab-cdef-0123-456789abcdef"})
	got := map[string]string{}
	for _, session := range o.SessionsList(false) {
		got[session.ID] = session.WorklaneID
	}
	if got["local-session"] != "wl_01234567-89ab-cdef-0123-456789abcdef" || got["remote-session"] != "" {
		t.Fatalf("initial associations = %#v", got)
	}
	o.SetSessionWorklaneIDs(nil)
	for _, session := range o.SessionsList(false) {
		if session.ID == "local-session" && session.WorklaneID != "" {
			t.Fatalf("closed lane association remained: %q", session.WorklaneID)
		}
	}
}

func TestSessionStartedPublishesKnownWorklaneAndRestoresIt(t *testing.T) {
	var events []any
	o := NewOffice(120, nil, nil, func(event any) { events = append(events, event) })
	lane := "wl_01234567-89ab-cdef-0123-456789abcdef"
	o.WorklaneFor = func(string) string { return lane }
	for _, sid := range []string{"hook-session", "codex:thread-id"} {
		_, msg := o.IngestEvent(map[string]any{"type": "session_started", "sessionId": sid, "worklaneId": lane})
		if msg != "" {
			t.Fatal(msg)
		}
		published := events[len(events)-1].(map[string]any)
		if published["type"] != "session_started" || published["worklaneId"] != lane {
			t.Fatalf("session_started event for %s omitted worklane: %#v", sid, published)
		}
		var found bool
		for _, session := range o.SessionsList(false) {
			if session.ID == sid {
				found = true
				if session.WorklaneID != lane {
					t.Fatalf("session %s worklane=%q", sid, session.WorklaneID)
				}
			}
		}
		if !found {
			t.Fatalf("session %s missing after start", sid)
		}
		_, _ = o.IngestEvent(map[string]any{"type": "session_ended", "sessionId": sid})
		_, msg = o.IngestEvent(map[string]any{"type": "session_started", "sessionId": sid, "worklaneId": lane})
		if msg != "" {
			t.Fatalf("restored session %s: error=%q", sid, msg)
		}
		published = events[len(events)-1].(map[string]any)
		if published["type"] != "session_started" || published["worklaneId"] != lane {
			t.Fatalf("restored session %s event omitted worklane: %#v", sid, published)
		}
	}
}

func TestSnapshotOnlyPublishesWorklaneIDToTrustedClients(t *testing.T) {
	o := NewOffice(120, nil, nil, nil)
	if _, msg := o.IngestEvent(map[string]any{"type": "session_started", "sessionId": "snapshot-session"}); msg != "" {
		t.Fatal(msg)
	}
	o.SetSessionWorklaneIDs(map[string]string{"snapshot-session": "wl_01234567-89ab-cdef-0123-456789abcdef"})
	readOnly := o.BuildSnapshot(false, "")
	readOnlySessions := readOnly["sessions"].([]Session)
	if len(readOnlySessions) != 1 || readOnlySessions[0].WorklaneID != "" {
		t.Fatalf("read-only snapshot exposed Worklane ID: %#v", readOnlySessions)
	}
	trusted := o.BuildSnapshot(true, "ui-token")
	trustedSessions := trusted["sessions"].([]Session)
	if len(trustedSessions) != 1 || trustedSessions[0].WorklaneID != "wl_01234567-89ab-cdef-0123-456789abcdef" {
		t.Fatalf("trusted snapshot missed Worklane ID: %#v", trustedSessions)
	}
}

func TestReadOnlyRedactionHidesWorklaneMetadata(t *testing.T) {
	got := RedactForReadOnly(map[string]any{"type": "snapshot", "uiToken": "secret", "worklanes": []any{map[string]any{"id": "wl", "room": "private · project"}}, "sessions": []any{map[string]any{"id": "s", "worklaneId": "wl"}}}).(map[string]any)
	if _, ok := got["worklanes"]; ok {
		t.Fatal("read-only snapshot included Worklane catalogue")
	}
	sessions := got["sessions"].([]any)
	if _, ok := sessions[0].(map[string]any)["worklaneId"]; ok {
		t.Fatal("read-only session included Worklane ID")
	}
	if _, ok := got["uiToken"]; ok {
		t.Fatal("read-only snapshot included UI token")
	}
	if RedactForReadOnly(map[string]any{"type": "worklanes", "worklanes": []any{}}) != nil {
		t.Fatal("read-only update was not suppressed")
	}
}

func TestSessionModelFallsBackToClaudeTranscript(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "session.jsonl")
	content := `{"type":"assistant","timestamp":"2026-06-01T12:00:00Z","message":{"model":"claude-sonnet-4-5","id":"m1","content":[{"type":"tool_use","name":"Bash","input":{"command":"printf safe"}}]}}` + "\n"
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	office := NewOffice(120, nil, nil, nil)
	office.ConfigureStorage(root, []string{root}, nil, nil)
	if _, errMsg := office.IngestEvent(map[string]any{
		"type": "session_started", "sessionId": "claude-model-fallback", "transcriptPath": path,
	}); errMsg != "" {
		t.Fatalf("IngestEvent: %s", errMsg)
	}
	sessions := office.SessionsList(true)
	if len(sessions) != 1 || sessions[0].Model != "claude-sonnet-4-5" {
		t.Fatalf("session model = %+v, want transcript model", sessions)
	}
	private, ok := office.InspectAgent("main:claude-model-fallback", false)
	if !ok || private["transcriptReason"] != "needs the office token" {
		t.Fatalf("private inspection = %#v, want token reason", private)
	}
	if _, included := private["transcript"]; included {
		t.Fatal("transcript must not be included without the office token")
	}
	public, ok := office.InspectAgent("main:claude-model-fallback", true)
	if !ok {
		t.Fatal("text-enabled inspection missing")
	}
	transcriptEntries, ok := public["transcript"].([]transcript.Entry)
	if !ok || len(transcriptEntries) != 0 {
		t.Fatalf("transcript = %#v, want tool calls excluded", public["transcript"])
	}
	office.settings.LogPrompts = "off"
	off, _ := office.InspectAgent("main:claude-model-fallback", true)
	if off["transcriptReason"] != "prompts off" {
		t.Fatalf("prompts-off reason = %v", off["transcriptReason"])
	}
	office.settings.LogPrompts = "summary"
	_, errMsg := office.IngestEvent(map[string]any{
		"type": "session_started", "sessionId": "claude-hook-model-wins", "model": "hook-model", "transcriptPath": path,
	})
	if errMsg != "" {
		t.Fatalf("IngestEvent with hook model: %s", errMsg)
	}
	var hookModel string
	for _, session := range office.SessionsList(true) {
		if session.ID == "claude-hook-model-wins" {
			hookModel = session.Model
		}
	}
	if hookModel != "hook-model" {
		t.Fatalf("hook model = %q, want hook model to take precedence", hookModel)
	}
	_, errMsg = office.IngestEvent(map[string]any{"type": "session_started", "sessionId": "transcript-no-path"})
	if errMsg != "" {
		t.Fatalf("IngestEvent without transcript path: %s", errMsg)
	}
	noPath, _ := office.InspectAgent("main:transcript-no-path", true)
	if noPath["transcriptReason"] != "no transcript path yet" {
		t.Fatalf("no-path reason = %v", noPath["transcriptReason"])
	}
	_, errMsg = office.IngestEvent(map[string]any{
		"type": "session_started", "sessionId": "transcript-file-gone", "transcriptPath": filepath.Join(root, "gone.jsonl"),
	})
	if errMsg != "" {
		t.Fatalf("IngestEvent with missing transcript file: %s", errMsg)
	}
	fileGone, _ := office.InspectAgent("main:transcript-file-gone", true)
	if fileGone["transcriptReason"] != "transcript file not found" {
		t.Fatalf("missing-file reason = %v", fileGone["transcriptReason"])
	}
}

func TestInspectCodexMainShowsAsyncQuestionsOnlyWithTextAccess(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "rollout-test.jsonl")
	office := NewOffice(120, nil, nil, nil)
	office.ConfigureStorage(root, []string{root}, nil, nil)
	if _, msg := office.IngestEvent(map[string]any{
		"type": "session_started", "sessionId": "codex:async-question", "client": "codex", "transcriptPath": path,
	}); msg != "" {
		t.Fatal(msg)
	}
	if _, msg := office.IngestEvent(map[string]any{
		"type": "session_prompt", "sessionId": "codex:async-question", "text": "continue the current task",
	}); msg != "" {
		t.Fatal(msg)
	}
	rolloutAt := time.Now().Add(time.Second).UTC().Format(time.RFC3339Nano)
	rollout := `{"type":"event_msg","timestamp":"` + rolloutAt + `","payload":{"type":"item_completed","item":{"id":"q1","type":"agentMessage","delivery":"async","questions":[{"title":"Which route?","options":["Local","Remote"]}]}}}` + "\n"
	if err := os.WriteFile(path, []byte(rollout), 0o600); err != nil {
		t.Fatal(err)
	}
	private, ok := office.InspectAgent("main:codex:async-question", false)
	if !ok {
		t.Fatal("private inspect missing")
	}
	privateMain := private["main"].(SessionMain)
	if len(privateMain.AsyncQuestions) != 0 {
		t.Fatalf("private inspection leaked questions: %+v", privateMain.AsyncQuestions)
	}
	public, ok := office.InspectAgent("main:codex:async-question", true)
	if !ok {
		t.Fatal("text-enabled inspect missing")
	}
	main := public["main"].(SessionMain)
	if len(main.AsyncQuestions) != 1 || main.AsyncQuestions[0].Question != "Which route?" || len(main.AsyncQuestions[0].Options) != 2 {
		t.Fatalf("async questions = %+v", main.AsyncQuestions)
	}
}

func TestControllableSessionsTrackLocalRemoteAndDisconnect(t *testing.T) {
	var broadcasts []map[string]any
	o := NewOffice(120, nil, nil, func(value any) {
		if event, ok := value.(map[string]any); ok {
			broadcasts = append(broadcasts, event)
		}
	})
	o.SetLocalControllableSessions(map[string]string{"local-s1": "pn_12345678-1234-1234-1234-123456789abc"})
	if _, errMsg := o.IngestEvent(map[string]any{"type": "session_started", "sessionId": "local-s1"}); errMsg != "" {
		t.Fatal(errMsg)
	}
	if got := sessionControllable(o.SessionsList(false), "local-s1"); !got {
		t.Fatal("local Zentty session was not marked controllable")
	}
	o.SetLocalControllableSessions(nil)
	if got := sessionControllable(o.SessionsList(false), "local-s1"); got {
		t.Fatal("local session remained controllable after pane disappeared")
	}
	if len(broadcasts) == 0 || broadcasts[len(broadcasts)-1]["type"] != "session_registry" || broadcasts[len(broadcasts)-1]["controllable"] != false {
		t.Fatalf("control removal broadcast = %#v", broadcasts)
	}

	if _, errMsg := o.IngestEvent(map[string]any{"type": "session_started", "sessionId": "work/codex:remote-1", "origin": "work", "client": "codex"}); errMsg != "" {
		t.Fatal(errMsg)
	}
	o.SetRemoteControllableSessions("work", []string{"evil/codex:remote-1", "work/other/nested", "work/codex:remote-1"})
	if got := sessionControllable(o.SessionsList(false), "work/codex:remote-1"); !got {
		t.Fatal("own-origin companion session was not marked controllable")
	}
	o.ClearRemoteControllableSessions("work")
	if got := sessionControllable(o.SessionsList(false), "work/codex:remote-1"); got {
		t.Fatal("remote session remained controllable after companion disconnect")
	}
}

func sessionControllable(sessions []Session, id string) bool {
	for _, session := range sessions {
		if session.ID == id {
			return session.Controllable
		}
	}
	return false
}

func TestSessionMentionNamesAreDerivedForListsSnapshotsAndEvents(t *testing.T) {
	var events []map[string]any
	office := NewOffice(120, nil, nil, func(raw any) {
		if event, ok := raw.(map[string]any); ok {
			events = append(events, event)
		}
	})
	for _, session := range []map[string]any{
		{"sessionId": "ab12345", "title": "Claude One", "cwd": "/tmp/office"},
		{"sessionId": "codex-mention", "client": "codex", "title": "Codex One", "cwd": "/tmp/office"},
		{"sessionId": "antigravity:mention", "client": "antigravity", "title": "Agy One", "cwd": "/tmp/office"},
		{"sessionId": "gemini-mention", "client": "gemini", "title": "Gemini One"},
	} {
		session["type"] = "session_started"
		if _, errMsg := office.IngestEvent(session); errMsg != "" {
			t.Fatal(errMsg)
		}
	}
	want := map[string]string{
		"ab12345":             "claude-office-ab",
		"codex-mention":       "codex-office-co",
		"antigravity:mention": "agy-office-me",
		"gemini-mention":      "",
	}
	assertMentions := func(sessions []Session) {
		t.Helper()
		for _, session := range sessions {
			if got := session.Mention; got != want[session.ID] {
				t.Errorf("%s mention = %q, want %q", session.ID, got, want[session.ID])
			}
		}
	}
	assertMentions(office.SessionsList(false))
	snapshot, ok := office.BuildSnapshot(true, "")["sessions"].([]Session)
	if !ok {
		t.Fatalf("snapshot sessions have type %T", office.BuildSnapshot(true, "")["sessions"])
	}
	assertMentions(snapshot)
	for _, event := range events {
		if event["type"] != "session_started" {
			continue
		}
		sid, _ := event["sessionId"].(string)
		if got, _ := event["mention"].(string); got != want[sid] {
			t.Errorf("session_started %s mention = %q, want %q", sid, got, want[sid])
		}
	}

	if _, errMsg := office.IngestEvent(map[string]any{"type": "session_started", "sessionId": "ab12345", "title": "Claude Renamed"}); errMsg != "" {
		t.Fatal(errMsg)
	}
	updated := office.SessionsList(false)
	for _, session := range updated {
		if session.ID == "ab12345" && session.Mention != "claude-office-ab" {
			t.Fatalf("renamed session mention = %q, want folder-and-id name", session.Mention)
		}
	}
	if got, _ := events[len(events)-1]["mention"].(string); got != "claude-office-ab" {
		t.Fatalf("updated session event mention = %q, want folder-and-id name", got)
	}
}

func TestTranscriptModelFallbackIsClaudeOnlyAndRateLimited(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "session.jsonl")
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	office := NewOffice(120, nil, nil, nil)
	office.ConfigureStorage(root, []string{root}, nil, nil)
	for _, event := range []map[string]any{
		{"type": "session_started", "sessionId": "codex-no-model", "client": "codex", "transcriptPath": path},
		{"type": "agent_working", "sessionId": "codex-no-model"},
		{"type": "agent_working", "sessionId": "codex-no-model"},
	} {
		if _, errMsg := office.IngestEvent(event); errMsg != "" {
			t.Fatalf("IngestEvent(%v): %s", event, errMsg)
		}
	}
	if s := office.sessions["codex-no-model"]; s.transcriptModelCheckedAt != 0 || s.Model != "" {
		t.Fatalf("Codex transcript was checked: checkedAt=%d model=%q", s.transcriptModelCheckedAt, s.Model)
	}

	if _, errMsg := office.IngestEvent(map[string]any{"type": "session_started", "sessionId": "claude-rate-limit", "client": "claude", "transcriptPath": path}); errMsg != "" {
		t.Fatal(errMsg)
	}
	s := office.sessions["claude-rate-limit"]
	if s.transcriptModelCheckedAt == 0 {
		t.Fatal("Claude transcript check timestamp was not recorded")
	}
	modelRow := `{"type":"assistant","message":{"model":"claude-sonnet-4-5"}}` + "\n"
	if err := os.WriteFile(path, []byte(modelRow), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, errMsg := office.IngestEvent(map[string]any{"type": "agent_working", "sessionId": "claude-rate-limit"}); errMsg != "" {
		t.Fatal(errMsg)
	}
	if s.Model != "" {
		t.Fatalf("Claude transcript reread before cooldown: model=%q", s.Model)
	}
	s.transcriptModelCheckedAt = time.Now().Add(-31 * time.Second).UnixMilli()
	if _, errMsg := office.IngestEvent(map[string]any{"type": "agent_working", "sessionId": "claude-rate-limit"}); errMsg != "" {
		t.Fatal(errMsg)
	}
	if s.Model != "claude-sonnet-4-5" {
		t.Fatalf("Claude model after cooldown = %q", s.Model)
	}
}

func TestInspectWorkerPrivacyCountsParentAndReportedTranscript(t *testing.T) {
	root := t.TempDir()
	sessionPath := filepath.Join(root, "session.jsonl")
	workerPath := filepath.Join(root, "subagents", "worker-transcript.jsonl")
	if err := os.MkdirAll(filepath.Dir(workerPath), 0o700); err != nil {
		t.Fatal(err)
	}
	transcriptText := `{"type":"assistant","timestamp":"2026-06-01T12:00:00Z","message":{"id":"worker-reply","content":[{"type":"text","text":"Worker finished the fixture"}]}}` + "\n"
	if err := os.WriteFile(workerPath, []byte(transcriptText), 0o600); err != nil {
		t.Fatal(err)
	}
	office := NewOffice(120, nil, nil, nil)
	office.ConfigureStorage(root, []string{root}, nil, nil)
	for _, event := range []map[string]any{
		{"type": "session_started", "sessionId": "worker-session", "client": "claude", "transcriptPath": sessionPath},
		{"type": "agent_spawned", "sessionId": "worker-session", "agent": map[string]any{"id": "worker-parent", "name": "Parent", "role": "coordinator"}},
		{"type": "agent_linked", "sessionId": "worker-session", "agentId": "worker-parent", "subagentId": "parent-sub"},
		{"type": "agent_spawned", "sessionId": "worker-session", "agent": map[string]any{"id": "worker-child", "name": "Child", "role": "coder", "task": "Inspect fixture", "parentSubagentId": "parent-sub"}},
		{"type": "agent_working", "sessionId": "worker-session", "agentId": "worker-child", "tool": "Bash", "status": "running: echo fixture"},
		{"type": "agent_working", "sessionId": "worker-session", "agentId": "worker-child", "tool": "Read", "status": "failed: /tmp/private.txt", "failed": true},
		{"type": "agent_completed", "sessionId": "worker-session", "agentId": "worker-child", "result": "Private worker result", "agentTranscriptPath": workerPath},
	} {
		if _, errMsg := office.IngestEvent(event); errMsg != "" {
			t.Fatalf("IngestEvent(%v): %s", event, errMsg)
		}
	}

	private, ok := office.InspectAgent("worker-child", false)
	if !ok {
		t.Fatal("private worker inspection missing")
	}
	agent := private["agent"].(Agent)
	if agent.Result != "" || agent.Status != "" || agent.LastStatus != "" || agent.Task != "Inspect fixture" {
		t.Fatalf("private agent = %+v, want text fields cleared and task retained", agent)
	}
	activity := private["activity"].([]ActivityEntry)
	for _, entry := range activity {
		if (entry.Kind == "status" || entry.Kind == "completed") && entry.Text != "" {
			t.Fatalf("private activity = %+v, want text cleared", entry)
		}
	}
	if len(activity) != 3 || activity[0].Tool != "Bash" || !activity[1].Failed {
		t.Fatalf("private activity = %+v, want tool metadata retained", activity)
	}
	counts := private["toolCounts"].(map[string]int)
	if counts["Bash"] != 1 || counts["Read"] != 0 {
		t.Fatalf("worker toolCounts = %v, want Bash: 1 and failed Read excluded", counts)
	}
	if private["parent"].(map[string]string)["id"] != "worker-parent" {
		t.Fatalf("worker parent = %#v, want live parent", private["parent"])
	}
	if _, exposed := private["transcript"]; exposed || private["transcriptReason"] != "needs the office token" {
		t.Fatalf("private transcript fields = %#v", private)
	}

	public, ok := office.InspectAgent("worker-child", true)
	if !ok {
		t.Fatal("public worker inspection missing")
	}
	publicAgent := public["agent"].(Agent)
	if publicAgent.Result != "Private worker result" || publicAgent.TranscriptPath != workerPath {
		t.Fatalf("public agent = %+v, want result and reported transcript path", publicAgent)
	}
	entries, ok := public["transcript"].([]transcript.Entry)
	if !ok || len(entries) != 1 || entries[0].Text != "Worker finished the fixture" {
		t.Fatalf("worker transcript = %#v", public["transcript"])
	}
}

func TestInferredWorkerTranscriptPathValidatesIDs(t *testing.T) {
	base := filepath.Join(t.TempDir(), "session.jsonl")
	want := filepath.Join(filepath.Dir(base), "session-id", "subagents", "agent-worker_id-1.jsonl")
	if got := inferredAgentTranscriptPath(base, "session-id", "worker_id-1"); got != want {
		t.Fatalf("inferred path = %q, want %q", got, want)
	}
	for _, id := range []string{"../escape", "worker/name", ""} {
		if got := inferredAgentTranscriptPath(base, "session-id", id); got != "" {
			t.Fatalf("inferred path for unsafe id %q = %q, want empty", id, got)
		}
	}
	if got := inferredAgentTranscriptPath(base, "../session", "worker"); got != "" {
		t.Fatalf("inferred path for unsafe session id = %q, want empty", got)
	}

	root := t.TempDir()
	sessionPath := filepath.Join(root, "project", "session-id.jsonl")
	inferredPath := inferredAgentTranscriptPath(sessionPath, "session-id", "worker_id-1")
	if err := os.MkdirAll(filepath.Dir(inferredPath), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(inferredPath, []byte(`{"type":"assistant","message":{"id":"worker","content":[{"type":"text","text":"Inferred worker transcript"}]}}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	office := NewOffice(120, nil, nil, nil)
	office.ConfigureStorage(root, []string{root}, nil, nil)
	for _, event := range []map[string]any{
		{"type": "session_started", "sessionId": "session-id", "client": "claude", "transcriptPath": sessionPath},
		{"type": "agent_started", "sessionId": "session-id", "subagentId": "worker_id-1", "agentType": "coder"},
	} {
		if _, errMsg := office.IngestEvent(event); errMsg != "" {
			t.Fatalf("IngestEvent(%v): %s", event, errMsg)
		}
	}
	inspection, ok := office.InspectAgent("worker_id-1", true)
	if !ok {
		t.Fatal("inferred worker inspection missing")
	}
	entries, ok := inspection["transcript"].([]transcript.Entry)
	if !ok || len(entries) != 1 || entries[0].Text != "Inferred worker transcript" {
		t.Fatalf("inferred worker transcript = %#v", inspection["transcript"])
	}
}

func TestSubagentLifecycleReusesSpawnedAgent(t *testing.T) {
	tests := []struct {
		name   string
		events []map[string]any
	}{
		{
			name: "background linked after start",
			events: []map[string]any{
				{"type": "session_started", "sessionId": "s"},
				{"type": "agent_spawned", "sessionId": "s", "agent": map[string]any{"id": "agent-tool-1", "name": "Explore", "role": "Explore", "agentType": "Explore"}},
				{"type": "agent_started", "sessionId": "s", "subagentId": "sub-1", "agentType": "Explore"},
				{"type": "agent_linked", "sessionId": "s", "agentId": "agent-tool-1", "subagentId": "sub-1"},
				{"type": "agent_working", "sessionId": "s", "agentId": "sub-1", "status": "reading"},
				{"type": "agent_completed", "sessionId": "s", "agentId": "sub-1", "result": "done"},
			},
		},
		{
			name: "foreground post tool completion",
			events: []map[string]any{
				{"type": "session_started", "sessionId": "s"},
				{"type": "agent_spawned", "sessionId": "s", "agent": map[string]any{"id": "agent-tool-2", "name": "Explore", "role": "Explore", "agentType": "Explore"}},
				{"type": "agent_started", "sessionId": "s", "subagentId": "sub-2", "agentType": "Explore"},
				{"type": "agent_working", "sessionId": "s", "agentId": "sub-2", "status": "reading"},
				{"type": "agent_completed", "sessionId": "s", "agentId": "sub-2", "result": "done"},
				{"type": "agent_completed", "sessionId": "s", "agentId": "agent-tool-2", "result": "done"},
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			o := NewOffice(120, nil, nil, nil)
			for _, ev := range tt.events {
				if _, msg := o.IngestEvent(ev); msg != "" {
					t.Fatalf("IngestEvent(%v): %s", ev, msg)
				}
			}
			if len(o.LiveAgents()) != 0 {
				t.Fatalf("live agents after completion: %+v", o.LiveAgents())
			}
			if len(o.agents) != 1 {
				t.Fatalf("agents = %d, want one", len(o.agents))
			}
			for id, ag := range o.agents {
				if ag.State != "completed" || ag.SubagentID == "" || o.subagentMap[ag.SubagentID] != id {
					t.Fatalf("agent/map mismatch: agent=%+v map=%v", ag, o.subagentMap)
				}
			}
		})
	}
}

func TestSubagentStartWithoutSpawnedCreatesAgent(t *testing.T) {
	o := NewOffice(120, nil, nil, nil)
	if _, msg := o.IngestEvent(map[string]any{"type": "agent_started", "sessionId": "s", "subagentId": "orphan-1", "agentType": "coder"}); msg != "" {
		t.Fatalf("agent_started: %s", msg)
	}
	if len(o.agents) != 1 || o.agents["orphan-1"] == nil {
		t.Fatalf("expected fallback agent, got %+v", o.agents)
	}
}

func TestMainActivityTracksToolNamesCountsAndFailures(t *testing.T) {
	office := NewOffice(120, nil, nil, nil)
	for _, event := range []map[string]any{
		{"type": "session_started", "sessionId": "tools-s1"},
		{"type": "agent_spawned", "sessionId": "tools-s1", "agent": map[string]any{
			"id": "worker-tools-1", "name": "Worker", "role": "coder",
		}},
		{"type": "agent_working", "sessionId": "tools-s1", "tool": "Bash", "status": "Bash: echo hello"},
		{"type": "agent_working", "sessionId": "tools-s1", "tool": "Bash", "status": "Bash: printf ready"},
		{"type": "agent_working", "sessionId": "tools-s1", "tool": "Edit", "status": "Edit: /tmp/fake.txt"},
		{"type": "agent_working", "sessionId": "tools-s1", "tool": "Edit", "status": "Edit failed: /tmp/fake.txt", "failed": true},
		{"type": "agent_working", "sessionId": "tools-s1", "status": "idle status without tool"},
		{"type": "agent_working", "sessionId": "tools-s1", "agentId": "worker-tools-1", "tool": "Read", "status": "Read: /tmp/demo", "failed": true},
	} {
		if _, errMsg := office.IngestEvent(event); errMsg != "" {
			t.Fatalf("IngestEvent(%v): %s", event, errMsg)
		}
	}

	mainRaw, ok := office.InspectAgent("main:tools-s1", true)
	if !ok {
		t.Fatal("main inspection missing")
	}
	counts, ok := mainRaw["toolCounts"].(map[string]int)
	if !ok {
		t.Fatalf("toolCounts has type %T, want map[string]int", mainRaw["toolCounts"])
	}
	if counts["Bash"] != 2 || counts["Edit"] != 1 || len(counts) != 2 {
		t.Fatalf("toolCounts = %v, want Bash: 2 and Edit: 1 (failed duplicate and tool-less status must not count)", counts)
	}
	mainActivity, ok := mainRaw["activity"].([]ActivityEntry)
	if !ok {
		t.Fatalf("activity has type %T, want []ActivityEntry", mainRaw["activity"])
	}
	var mainTools int
	for _, entry := range mainActivity {
		if entry.Kind == "status" && entry.Tool == "Bash" {
			mainTools++
		}
	}
	if mainTools != 2 {
		t.Fatalf("main status entries with tool Bash = %d, want 2", mainTools)
	}
	privateRaw, ok := office.InspectAgent("main:tools-s1", false)
	if !ok {
		t.Fatal("main inspection without text missing")
	}
	privateActivity := privateRaw["activity"].([]ActivityEntry)
	for _, entry := range privateActivity {
		if entry.Kind == "status" && entry.Tool != "" && entry.Text != "" {
			t.Fatalf("private status = %+v, want empty text and retained tool", entry)
		}
	}
	privateMain := privateRaw["main"].(SessionMain)
	if privateMain.LastStatus != "" {
		t.Fatalf("private main lastStatus = %q, want empty", privateMain.LastStatus)
	}
	publicActivity := mainRaw["activity"].([]ActivityEntry)
	for _, entry := range publicActivity {
		if entry.Kind == "status" && entry.Text == "" {
			t.Fatalf("text-enabled status lost its text: %+v", entry)
		}
	}

	workerRaw, ok := office.InspectAgent("worker-tools-1", true)
	if !ok {
		t.Fatal("worker inspection missing")
	}
	workerActivity, ok := workerRaw["activity"].([]ActivityEntry)
	if !ok || len(workerActivity) != 1 {
		t.Fatalf("worker activity = %#v, want one tool status", workerRaw["activity"])
	}
	if workerActivity[0].Tool != "Read" || !workerActivity[0].Failed {
		t.Fatalf("worker activity = %+v, want Read failure", workerActivity[0])
	}
	if workerRaw["toolCounts"].(map[string]int)["Read"] != 0 {
		t.Fatalf("worker toolCounts = %#v, want failed Read excluded", workerRaw["toolCounts"])
	}
}

func TestOfficeReducerRecapSignalsAndStatus(t *testing.T) {
	home := t.TempDir()
	db, err := chat.OpenDB(home)
	if err != nil {
		t.Fatalf("OpenDB: %v", err)
	}
	defer db.Close()

	recap, err := NewRecap(db.Raw())
	if err != nil {
		t.Fatalf("NewRecap: %v", err)
	}

	var broadcasts []any
	office := NewOffice(120, nil, recap, func(ev any) {
		broadcasts = append(broadcasts, ev)
	})
	office.Health = NewHealth("test", true, func() (int, int, int) {
		a, s := office.Counts()
		return a, 0, s
	}, nil)

	// 1. SessionStart
	resp, errMsg := office.IngestEvent(map[string]any{
		"type":      "session_started",
		"sessionId": "sess-1",
		"cwd":       "/tmp/my-app",
		"source":    "startup",
	})
	if errMsg != "" || resp["ok"] != true {
		t.Fatalf("session_started failed: %v %s", resp, errMsg)
	}

	// 2. SubagentStart + agent_working + agent_completed
	_, errMsg = office.IngestEvent(map[string]any{
		"type":       "agent_started",
		"sessionId":  "sess-1",
		"subagentId": "sub-1",
		"agentType":  "code-reviewer",
	})
	if errMsg != "" {
		t.Fatalf("agent_started failed: %s", errMsg)
	}
	if len(office.LiveAgents()) != 1 {
		t.Fatalf("expected 1 live agent, got %d", len(office.LiveAgents()))
	}

	_, errMsg = office.IngestEvent(map[string]any{
		"type":      "agent_working",
		"sessionId": "sess-1",
		"agentId":   "sub-1",
		"status":    "Running tests",
		"signals": []any{
			map[string]any{"kind": "test_failed", "target": "unit", "command": "go test ./...", "exitCode": 1},
		},
	})
	if errMsg != "" {
		t.Fatalf("agent_working failed: %s", errMsg)
	}

	_, errMsg = office.IngestEvent(map[string]any{
		"type":      "agent_completed",
		"sessionId": "sess-1",
		"agentId":   "sub-1",
		"result":    "done",
	})
	if errMsg != "" {
		t.Fatalf("agent_completed failed: %s", errMsg)
	}
	if len(office.LiveAgents()) != 0 {
		t.Fatalf("expected 0 live agents after completion")
	}

	// 3. Status ingestion + payroll recap
	if msg := ValidateStatus(map[string]any{"type": "session_status", "sessionId": "sess-1", "cost": 0.42}); msg != "" {
		t.Fatalf("ValidateStatus: %s", msg)
	}
	office.Status.Ingest(map[string]any{
		"type":      "session_status",
		"sessionId": "sess-1",
		"cost":      0.42,
		"context":   map[string]any{"used": 1000.0, "size": 200000.0, "input": 800.0, "output": 200.0},
	})

	today := recap.Today()
	if today.Sessions != 1 || today.AgentsSpawned != 1 || today.AgentsCompleted != 1 || today.TestsFailed != 1 || today.CostUSD != 0.42 {
		t.Fatalf("unexpected recap stats: %+v", today)
	}

	// 4. Signal ring redaction
	publicSigs := office.Signals.List(0, "", false)
	if len(publicSigs) != 1 || publicSigs[0].Command != "" {
		t.Fatalf("expected command stripped for non-token signal read, got %+v", publicSigs)
	}
	fullSigs := office.Signals.List(0, "", true)
	if len(fullSigs) != 1 || fullSigs[0].Command != "go test ./..." {
		t.Fatalf("expected command preserved for token signal read, got %+v", fullSigs)
	}

	// 5. agy -c resume after exited
	_, _ = office.IngestEvent(map[string]any{
		"type":      "session_ended",
		"sessionId": "antigravity:conv-1",
		"reason":    "exited",
	})
	_, _ = office.IngestEvent(map[string]any{
		"type":      "session_started",
		"sessionId": "antigravity:conv-1",
		"source":    "startup",
	})
	_, _ = office.IngestEvent(map[string]any{
		"type":      "session_ended",
		"sessionId": "antigravity:conv-1",
		"reason":    "exited",
	})
	_, _ = office.IngestEvent(map[string]any{
		"type":      "session_prompt",
		"sessionId": "antigravity:conv-1",
		"text":      "continue",
	})
	found := false
	for _, s := range office.SessionsList(true) {
		if s.ID == "antigravity:conv-1" && s.State == "active" && s.Source == "resume" {
			found = true
		}
	}
	if !found {
		t.Fatalf("expected agy -c session to revive with source=resume")
	}

	// 6. Stale sweep
	office.staleAfter = 1 * time.Millisecond
	time.Sleep(5 * time.Millisecond)
	office.SweepStale()
	if _, sessCount := office.Counts(); sessCount != 0 {
		t.Fatalf("expected 0 active sessions after stale sweep, got %d", sessCount)
	}
	if len(broadcasts) == 0 {
		t.Fatalf("expected broadcasts to be emitted")
	}
}

func TestPermissionReleaseFiltering(t *testing.T) {
	office := NewOffice(120, nil, nil, nil)
	_, _ = office.IngestEvent(map[string]any{
		"type":      "session_started",
		"sessionId": "s-perm",
		"source":    "startup",
	})
	_, _ = office.IngestEvent(map[string]any{
		"type":      "session_needs_you",
		"sessionId": "s-perm",
		"kind":      "permission",
		"toolName":  "Bash",
	})
	permID, _, ok := office.OpenPermissionWait(map[string]any{
		"type":       "session_needs_you",
		"sessionId":  "s-perm",
		"kind":       "permission",
		"answerable": true,
		"toolName":   "Bash",
		"callKey":    "ck-bash",
		"nonce":      "0123456789abcdef0123456789abcdef",
	}, 0)
	if !ok || permID == "" {
		t.Fatalf("expected OpenPermissionWait to succeed")
	}

	// session_tool_done for Read must NOT resolve Bash permission.
	_, _ = office.IngestEvent(map[string]any{
		"type":      "session_tool_done",
		"sessionId": "s-perm",
		"toolName":  "Read",
		"callKey":   "ck-read",
	})
	rec, exists := office.Perms.Get(permID)
	if !exists || rec.Status != "pending" {
		t.Fatalf("expected Bash permission to remain pending after Read, got %+v", rec)
	}

	// session_tool_done for Bash with matching callKey MUST resolve it.
	_, _ = office.IngestEvent(map[string]any{
		"type":      "session_tool_done",
		"sessionId": "s-perm",
		"toolName":  "Bash",
		"callKey":   "ck-bash",
	})
	rec, exists = office.Perms.Get(permID)
	if !exists || rec.Status != "resolved_elsewhere" {
		t.Fatalf("expected Bash permission to be resolved_elsewhere, got %+v", rec)
	}
}

func TestHandleAgyLogEntrySurfacingAndResolved(t *testing.T) {
	office := NewOffice(120, nil, nil, nil)
	_, _ = office.IngestEvent(map[string]any{
		"type":      "session_started",
		"sessionId": "antigravity:c-log",
		"client":    "antigravity",
		"source":    "startup",
	})
	_, _ = office.IngestEvent(map[string]any{
		"type":      "agent_working",
		"sessionId": "antigravity:c-log",
		"client":    "antigravity",
		"status":    "running: ls",
		"tool":      "run_command",
		"step":      42,
		"summary":   "ls -la",
	})
	if got := office.AgySessionForSurfacing(42); got != "antigravity:c-log" {
		t.Fatalf("AgySessionForSurfacing() = %q", got)
	}

	// Surfacing raises non-answerable permission hand (no Perms record).
	office.HandleAgyLogEntry(agy.LogEntry{Kind: "surfacing", Step: 42})
	if len(office.Perms.Pending()) != 0 {
		t.Fatalf("surfacing must not create an answerable permission")
	}
	sess := office.SessionsList(true)[0]
	if sess.Main.State != "needs-you" || sess.Main.NeedsYou == nil || sess.Main.NeedsYou.Kind != "permission" {
		t.Fatalf("expected non-answerable permission hand, got %+v", sess.Main)
	}

	// A detected screen menu is cleared by the corresponding resolved log line.
	office.SetScreenMenu("antigravity:c-log", &ScreenMenu{
		Kind: "agy-permission", Question: "Grant requested permission?",
		Options: []ScreenMenuOption{{Key: "1", Label: "Yes", Safe: true}},
	})
	sess = office.SessionsList(true)[0]
	if sess.Main.NeedsYou == nil || sess.Main.NeedsYou.Kind != "screen-menu" {
		t.Fatalf("expected screen-menu before resolution, got %+v", sess.Main)
	}
	office.HandleAgyLogEntry(agy.LogEntry{Kind: "resolved", ConversationID: "c-log", Step: 42})
	sess = office.SessionsList(true)[0]
	if sess.Main.State != "working" || sess.Main.NeedsYou != nil {
		t.Fatalf("expected working state after resolved, got %+v", sess.Main)
	}
}

func TestHandleAgyLogEntryCancelledEndsOnlyMatchingWorkingSession(t *testing.T) {
	const id = "0dbb9062-8eef-4391-88ea-8bbbd3432d82"
	const origin = "remote-work"
	sid := origin + "/" + agy.SessionPrefix + id
	var broadcasts []any
	office := NewOffice(120, nil, nil, func(ev any) { broadcasts = append(broadcasts, ev) })
	for _, event := range []map[string]any{
		{"type": "session_started", "sessionId": sid, "origin": origin, "client": "antigravity"},
		{"type": "session_prompt", "sessionId": sid, "origin": origin, "text": "working"},
	} {
		if _, errMsg := office.IngestEvent(event); errMsg != "" {
			t.Fatal(errMsg)
		}
	}
	office.mu.Lock()
	office.agyOpenSteps[sid] = agyOpenStep{step: 12, tool: "read_file", summary: "file", at: time.Now().UnixMilli()}
	office.mu.Unlock()

	office.HandleAgyLogEntryForOrigin(origin, agy.LogEntry{Kind: "cancelled", ConversationID: id})
	session := office.sessions[sid]
	if session == nil || session.State != "active" || session.Main.State != "idle" || session.Main.NeedsYou != nil || session.Main.LastTurnEndAt == 0 {
		t.Fatalf("cancel did not end the active turn cleanly: %+v", session)
	}
	office.mu.Lock()
	_, hasOpenStep := office.agyOpenSteps[sid]
	office.mu.Unlock()
	if hasOpenStep {
		t.Fatal("cancel left an agy open step")
	}
	foundTurnEnd := false
	for _, raw := range broadcasts {
		if ev, ok := raw.(map[string]any); ok && ev["type"] == "session_turn_end" && ev["sessionId"] == sid {
			foundTurnEnd = true
		}
	}
	if !foundTurnEnd {
		t.Fatalf("cancel did not use the session_turn_end path: %+v", broadcasts)
	}

	t.Run("needs-you", func(t *testing.T) {
		var events []any
		waitingOffice := NewOffice(120, nil, nil, func(ev any) { events = append(events, ev) })
		for _, event := range []map[string]any{
			{"type": "session_started", "sessionId": sid, "origin": origin, "client": "antigravity"},
			{"type": "session_needs_you", "sessionId": sid, "origin": origin, "kind": "permission", "toolName": "read_file"},
		} {
			if _, errMsg := waitingOffice.IngestEvent(event); errMsg != "" {
				t.Fatal(errMsg)
			}
		}
		waitingOffice.mu.Lock()
		waitingOffice.agyOpenSteps[sid] = agyOpenStep{step: 12, tool: "read_file", summary: "file", at: time.Now().UnixMilli()}
		waitingOffice.mu.Unlock()

		waitingOffice.HandleAgyLogEntryForOrigin(origin, agy.LogEntry{Kind: "cancelled", ConversationID: id})
		waitingSession := waitingOffice.sessions[sid]
		if waitingSession == nil || waitingSession.Main.State != "idle" || waitingSession.Main.NeedsYou != nil {
			t.Fatalf("cancel did not clear the needs-you state: %+v", waitingSession)
		}
	})

	for _, tc := range []struct {
		name   string
		origin string
		id     string
		state  string
	}{
		{name: "wrong origin", origin: "another-origin", id: id, state: "working"},
		{name: "unknown id", origin: origin, id: "ffffffff-ffff-4fff-8fff-ffffffffffff", state: "working"},
		{name: "inactive session", origin: origin, id: id, state: "ended"},
		{name: "already idle", origin: origin, id: id, state: "idle"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var events []any
			candidateOffice := NewOffice(120, nil, nil, func(ev any) { events = append(events, ev) })
			for _, event := range []map[string]any{
				{"type": "session_started", "sessionId": sid, "origin": origin, "client": "antigravity"},
				{"type": "session_prompt", "sessionId": sid, "origin": origin, "text": "working"},
			} {
				if _, errMsg := candidateOffice.IngestEvent(event); errMsg != "" {
					t.Fatal(errMsg)
				}
			}
			candidateOffice.mu.Lock()
			if tc.state == "idle" {
				candidateOffice.sessions[sid].Main.State = "idle"
			}
			candidateOffice.mu.Unlock()
			if tc.state == "ended" {
				_, _ = candidateOffice.IngestEvent(map[string]any{"type": "session_ended", "sessionId": sid, "origin": origin})
			}
			before := len(events)
			candidateOffice.HandleAgyLogEntryForOrigin(tc.origin, agy.LogEntry{Kind: "cancelled", ConversationID: tc.id})
			if len(events) != before {
				t.Fatalf("non-matching cancellation emitted events: %+v", events[before:])
			}
		})
	}
}

func TestInspectTranscriptStatsAndHookPrecedence(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "fixture.jsonl")
	const rows = `{"type":"user","timestamp":1000}
{"type":"assistant","timestamp":1500,"message":{"id":"one","model":"claude-fixture","usage":{"input_tokens":7,"output_tokens":2,"cache_creation_input_tokens":3},"content":[{"type":"text","text":"Fixture reply"},{"type":"tool_use","id":"t1","name":"Read"}]}}
{"type":"assistant","timestamp":3500,"message":{"id":"two","model":"claude-fixture","usage":{"input_tokens":20,"output_tokens":5,"cache_read_input_tokens":6}}}
`
	if err := os.WriteFile(path, []byte(rows), 0o600); err != nil {
		t.Fatal(err)
	}
	office := NewOffice(120, nil, nil, nil)
	office.ConfigureStorage(root, []string{root}, nil, nil)
	office.Status.Ingest(map[string]any{
		"type": "session_status", "sessionId": "fixture", "modelId": "claude-fixture",
		"context": map[string]any{"size": 200000.0},
	})
	ingest := func(event map[string]any) {
		t.Helper()
		event["sessionId"] = "fixture"
		if _, err := office.IngestEvent(event); err != "" {
			t.Fatal(err)
		}
	}
	ingest(map[string]any{"type": "session_started", "client": "claude", "transcriptPath": path})
	ingest(map[string]any{"type": "agent_spawned", "agent": map[string]any{"id": "fixture-worker", "name": "Fixture", "role": "coder"}})
	ingest(map[string]any{"type": "agent_completed", "agentId": "fixture-worker", "agentTranscriptPath": path})
	office.agents["fixture-worker"].CompletedAt = 4000

	for _, withText := range []bool{true, false} {
		main, _ := office.InspectAgent("main:fixture", withText)
		if main["contextTokens"] != int64(26) || main["contextLimit"] != 200000.0 {
			t.Fatalf("main stats = %v, %v", main["contextTokens"], main["contextLimit"])
		}
		worker, _ := office.InspectAgent("fixture-worker", withText)
		agent := worker["agent"].(Agent)
		if agent.Tokens == nil || *agent.Tokens != 43 || agent.DurationMs == nil || *agent.DurationMs != 3000 ||
			agent.ToolUses == nil || *agent.ToolUses != 1 || agent.Model != "claude-fixture" {
			t.Fatalf("derived worker stats = %+v", agent)
		}
		if derived := worker["derived"].([]string); len(derived) != 4 {
			t.Fatalf("derived = %v", derived)
		}
		for _, data := range []map[string]any{main, worker} {
			if _, hasTranscript := data["transcript"]; hasTranscript != withText {
				t.Fatalf("transcript present = %v, want %v", hasTranscript, withText)
			}
		}
	}

	ingest(map[string]any{
		"type": "agent_completed", "agentId": "fixture-worker", "tokens": 0.0,
		"durationMs": 1500.0, "toolUses": 2.0, "model": "claude-reported",
	})
	worker, _ := office.InspectAgent("fixture-worker", false)
	agent := worker["agent"].(Agent)
	if *agent.Tokens != 0 || *agent.DurationMs != 1500 || *agent.ToolUses != 2 ||
		agent.Model != "claude-reported" || worker["derived"] != nil {
		t.Fatalf("reported worker stats = %+v, derived = %v", agent, worker["derived"])
	}
}
