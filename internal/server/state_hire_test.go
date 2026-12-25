package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/alexpalyan/agent-office/internal/auth"
	"github.com/alexpalyan/agent-office/internal/authdb"
	"github.com/alexpalyan/agent-office/internal/config"
	"github.com/alexpalyan/agent-office/internal/hook"
	"github.com/alexpalyan/agent-office/internal/i18n"
	"github.com/alexpalyan/agent-office/internal/state"
	"github.com/alexpalyan/agent-office/internal/stateclient"
	"github.com/alexpalyan/agent-office/internal/statedb"
	"github.com/alexpalyan/agent-office/web"
)

func TestStateHireLaunchAndHiredAreSignedScopedAndCASUpdated(t *testing.T) {
	home := t.TempDir()
	tokens, err := auth.LoadOrInit(home)
	if err != nil {
		t.Fatal(err)
	}
	db, err := statedb.Open(home)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	store, err := authdb.NewClientStore(db)
	if err != nil {
		t.Fatal(err)
	}
	pair, err := store.CreatePairing("worker")
	if err != nil {
		t.Fatal(err)
	}
	clientRecord, err := store.Join(pair.Code, tokens.OfficeToken)
	if err != nil {
		t.Fatal(err)
	}
	srv := New(config.Runtime{HomeDir: home}, nil, Options{Tokens: tokens, Clients: store, Office: state.NewOffice(20, i18n.NewStore(web.Locales, "locales"), nil, nil), StateDB: db})
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()
	clientHome := t.TempDir()
	if err := auth.WriteClientConfig(clientHome, auth.ClientConfig{Name: clientRecord.Name, URL: ts.URL, Key: clientRecord.Key}); err != nil {
		t.Fatal(err)
	}
	client, err := stateclient.New(clientHome, 0)
	if err != nil {
		t.Fatal(err)
	}
	owner := &hook.Client{BaseURL: ts.URL, Token: tokens.OfficeToken}
	requesterPane := "pn_87654321-4321-4321-4321-cba987654321"
	if err := db.PutHired(statedb.Hired{PaneID: requesterPane, Agent: "claude", WorklaneID: "wl_12345678-1234-1234-1234-123456789abc", PID: 100, AgentPID: 101, BootTime: 100, CreatedAt: time.Now().UnixMilli()}); err != nil {
		t.Fatal(err)
	}
	deniedLaunch := statedb.Launch{LaunchID: "00000000000000000000000000000000", Agent: "claude", Model: "default", RolePrompt: "role", Task: "blocked", WorklaneID: "wl_12345678-1234-1234-1234-123456789abc", RequestedBy: requesterPane}
	deniedBody, _ := json.Marshal(deniedLaunch)
	status, _, err := owner.DoSigned(http.MethodPost, "/state/launches", deniedBody, time.Second)
	if err != nil || status != http.StatusForbidden {
		t.Fatalf("hired requester status=%d err=%v", status, err)
	}
	launch := statedb.Launch{LaunchID: "11111111111111111111111111111111", Agent: "claude", Model: "default", RolePrompt: "role", Task: "private task", BinPath: "/bin/claude", WorklaneID: "wl_12345678-1234-1234-1234-123456789abc", RequestedBy: "pn_11111111-1111-1111-1111-111111111111", State: "pending", CWD: "/tmp/project", Title: "Worker", ResumeSessionID: "claude:01234567-89ab-cdef-0123-456789abcdef"}
	launchBody, _ := json.Marshal(launch)
	status, _, err = owner.DoSigned(http.MethodPost, "/state/launches", launchBody, time.Second)
	if err != nil || status != http.StatusNoContent {
		t.Fatalf("create launch status=%d err=%v", status, err)
	}
	if _, err := db.GetLaunch(launch.LaunchID); err != nil {
		t.Fatal(err)
	}
	if _, err := client.ClaimLaunch(launch.LaunchID); err == nil {
		t.Fatal("client claimed the owner's launch")
	}
	claim, _, err := owner.DoSigned(http.MethodPost, "/state/launches/"+launch.LaunchID+"/claim", nil, time.Second)
	if err != nil || claim != http.StatusOK {
		t.Fatalf("owner claim status=%d err=%v", claim, err)
	}
	if _, err := client.ClaimLaunch(launch.LaunchID); err == nil {
		t.Fatal("second claim succeeded")
	}
	paneID := "pn_12345678-1234-1234-1234-123456789abc"
	recordBody, _ := json.Marshal(statedb.Hired{PaneID: paneID, LaunchID: launch.LaunchID, Agent: "claude", WorklaneID: launch.WorklaneID, PID: 100, AgentPID: 101, BootTime: 100, CreatedAt: time.Now().UnixMilli()})
	status, _, err = owner.DoSigned(http.MethodPost, "/state/hired", recordBody, time.Second)
	if err != nil || status != http.StatusNoContent {
		t.Fatalf("hired write status=%d err=%v", status, err)
	}
	wrongResume := []byte(`{"sessionId":"claude:abcdef01-2345-6789-abcd-ef0123456789","tool":"claude","paneId":"` + paneID + `","socket":"/tmp/zentty.sock","token":"0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"}`)
	status, resumeErrBody, err := owner.DoSigned(http.MethodPost, "/state/panes", wrongResume, time.Second)
	if err != nil || status != http.StatusOK || !strings.Contains(string(resumeErrBody), "resume-failed") {
		t.Fatalf("wrong resumed session status=%d body=%s err=%v", status, resumeErrBody, err)
	}
	stored, err := db.GetHiredForOrigin("", paneID)
	if err != nil || !stored.ResumeFailed || stored.SessionID != "claude:abcdef01-2345-6789-abcd-ef0123456789" {
		t.Fatalf("resume failure was not stored with the live pane: hired=%+v err=%v", stored, err)
	}
	clearSession := []byte(`{"sessionId":"claude:after-clear","tool":"claude","paneId":"` + paneID + `","socket":"/tmp/zentty.sock","token":"0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"}`)
	status, _, err = owner.DoSigned(http.MethodPost, "/state/panes", clearSession, time.Second)
	if err != nil || status != http.StatusNoContent {
		t.Fatalf("new session after /clear status=%d err=%v", status, err)
	}
	status, _, err = owner.DoSigned(http.MethodGet, "/state/hired/"+paneID, nil, time.Second)
	if err != nil || status != http.StatusOK {
		t.Fatalf("hired record disappeared after /clear: status=%d err=%v", status, err)
	}
	if err := ownerHiredPatch(t, owner, paneID, 101, 1735000000002); err != nil {
		t.Fatalf("answer-state update after /clear failed: %v", err)
	}
	readyBody, _ := json.Marshal(map[string]string{"paneId": paneID})
	status, _, err = owner.DoSigned(http.MethodPost, "/state/launches/"+launch.LaunchID+"/ready", readyBody, time.Second)
	if err != nil || status != http.StatusNoContent {
		t.Fatalf("ready status=%d err=%v", status, err)
	}
	if err := ownerHiredPatch(t, owner, paneID, 101, 1735000000000); err != nil {
		t.Fatal(err)
	}
	stored, err = db.GetHired(paneID)
	if err != nil || stored.LastAnswerAt == nil || *stored.LastAnswerAt != 1735000000000 {
		t.Fatalf("stored hired=%+v err=%v", stored, err)
	}
	conflictStatus, _, err := owner.DoSigned(http.MethodPatch, "/state/hired/"+paneID, []byte(`{"expectedAgentPid":999,"lastAnswerAt":1735000000001}`), time.Second)
	if err != nil || conflictStatus != http.StatusConflict {
		t.Fatalf("CAS conflict status=%d err=%v", conflictStatus, err)
	}
	stored, err = db.GetHired(paneID)
	if err != nil || stored.LastAnswerAt == nil || *stored.LastAnswerAt != 1735000000000 {
		t.Fatalf("CAS changed hired state: %+v err=%v", stored, err)
	}
	if _, err := client.GetHired(paneID); err == nil {
		t.Fatal("client read owner's hired record")
	}
	status, rehireRaw, err := owner.DoSigned(http.MethodGet, "/state/hired/"+paneID+"/rehire", nil, time.Second)
	if err != nil || status != http.StatusOK {
		t.Fatalf("rehire state status=%d err=%v", status, err)
	}
	var rehireState struct {
		Hired  statedb.Hired  `json:"hired"`
		Launch statedb.Launch `json:"launch"`
	}
	if err := json.Unmarshal(rehireRaw, &rehireState); err != nil || rehireState.Hired.SessionID != "claude:after-clear" || rehireState.Launch.CWD != "/tmp/project" || rehireState.Launch.Title != "Worker" || rehireState.Launch.BinPath != "/bin/claude" || rehireState.Launch.Task != "" {
		t.Fatalf("rehire state=%+v err=%v", rehireState, err)
	}
	if _, err := client.GetHiredForRehire(paneID); err == nil {
		t.Fatal("client read owner's rehire state")
	}
	if err := client.PatchHired(paneID, 101, statedb.HiredPatch{TranscriptPath: ptrString("/tmp/foreign")}); err == nil {
		t.Fatal("client patched owner's hired record")
	}
	if err := client.PutHired(statedb.Hired{PaneID: paneID, Agent: "claude", WorklaneID: launch.WorklaneID, PID: 100, AgentPID: 102, BootTime: 100, CreatedAt: time.Now().UnixMilli()}); err == nil {
		t.Fatal("client replaced pane owned by the office")
	}
	clientPaneID := "pn_22345678-1234-1234-1234-123456789abc"
	if err := db.PutHired(statedb.Hired{PaneID: clientPaneID, Agent: "gemini", WorklaneID: launch.WorklaneID, PID: 200, AgentPID: 201, BootTime: 100, CreatedAt: time.Now().UnixMilli(), Origin: clientRecord.Name}); err != nil {
		t.Fatal(err)
	}
	_, allRaw, err := owner.DoSigned(http.MethodGet, "/state/hired", nil, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	var all struct {
		Hired []statedb.Hired `json:"hired"`
	}
	if err := json.Unmarshal(allRaw, &all); err != nil || len(all.Hired) != 2 {
		t.Fatalf("office hired list=%+v err=%v", all, err)
	}
	if _, err := client.GetHired(clientPaneID); err != nil {
		t.Fatalf("client cannot read its own hired record: %v", err)
	}
	clientTimestamp := int64(1735000000002)
	if err := client.PatchHired(clientPaneID, 201, statedb.HiredPatch{LastAnswerAt: &clientTimestamp}); err != nil {
		t.Fatalf("client could not update own hired record: %v", err)
	}
	status, _, err = owner.DoSigned(http.MethodPatch, "/state/hired/"+clientPaneID, []byte(`{"expectedAgentPid":201,"lastAnswerAt":1735000000003}`), time.Second)
	if err != nil || status != http.StatusConflict {
		t.Fatalf("owner patched client record status=%d err=%v", status, err)
	}
	status, _, err = owner.DoSigned(http.MethodGet, "/state/hired/"+clientPaneID, nil, time.Second)
	if err != nil || status != http.StatusNotFound {
		t.Fatalf("owner read client record status=%d err=%v", status, err)
	}
	if err := client.DeleteHired(paneID); err == nil {
		t.Fatal("client deleted owner's record")
	}
	status, _, err = owner.DoSigned(http.MethodDelete, "/state/hired/"+clientPaneID, nil, time.Second)
	if err != nil || status != http.StatusNotFound {
		t.Fatalf("owner delete client record status=%d err=%v", status, err)
	}
	if _, err := db.GetHiredForOrigin(clientRecord.Name, clientPaneID); err != nil {
		t.Fatalf("foreign hired record changed: %v", err)
	}
	status, _, err = owner.DoSigned(http.MethodDelete, "/state/panes/claude:01234567-89ab-cdef-0123-456789abcdef", nil, time.Second)
	if err != nil || status != http.StatusNoContent {
		t.Fatalf("SessionEnd pane delete status=%d err=%v", status, err)
	}
	status, _, err = owner.DoSigned(http.MethodGet, "/state/hired/"+paneID, nil, time.Second)
	if err != nil || status != http.StatusOK {
		t.Fatalf("SessionEnd ended a live hired record: status=%d err=%v", status, err)
	}
	status, _, err = owner.DoSigned(http.MethodGet, "/state/hired/"+paneID+"/rehire", nil, time.Second)
	if err != nil || status != http.StatusOK {
		t.Fatalf("ended hired record unavailable for rehire: status=%d err=%v", status, err)
	}
}

func TestHiredRuntimeReportsOfficeInterruptAndLaterPrompt(t *testing.T) {
	home := t.TempDir()
	tokens, err := auth.LoadOrInit(home)
	if err != nil {
		t.Fatal(err)
	}
	db, err := statedb.Open(home)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	office := state.NewOffice(20, i18n.NewStore(web.Locales, "locales"), nil, nil)
	_, _ = office.IngestEvent(map[string]any{"type": "session_started", "sessionId": "claude:runtime-check", "client": "claude"})
	_, _ = office.IngestEvent(map[string]any{"type": "session_prompt", "sessionId": "claude:runtime-check", "text": "run a command"})
	paneID := "pn_12345678-1234-1234-1234-123456789abc"
	if err := db.PutHired(statedb.Hired{PaneID: paneID, Agent: "claude", WorklaneID: "wl_12345678-1234-1234-1234-123456789abc", PID: 100, AgentPID: 101, BootTime: 100, CreatedAt: time.Now().UnixMilli(), SessionID: "claude:runtime-check"}); err != nil {
		t.Fatal(err)
	}
	srv := New(config.Runtime{HomeDir: home}, nil, Options{Tokens: tokens, Office: office, StateDB: db})
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()
	owner := &hook.Client{BaseURL: ts.URL, Token: tokens.OfficeToken}
	getRuntime := func() stateclient.HiredRuntime {
		t.Helper()
		status, body, err := owner.DoSigned(http.MethodGet, "/state/hired/"+paneID+"/runtime", nil, time.Second)
		if err != nil || status != http.StatusOK {
			t.Fatalf("runtime status=%d err=%v", status, err)
		}
		var got stateclient.HiredRuntime
		if err := json.Unmarshal(body, &got); err != nil {
			t.Fatal(err)
		}
		return got
	}
	office.NoteSessionInterrupted("claude:runtime-check")
	interrupted := getRuntime()
	if interrupted.Session == nil || interrupted.Session.LastStatus != "interrupted from the office" || interrupted.Session.State != "idle" || interrupted.Session.LastInterruptedAt <= interrupted.Session.LastPromptAt {
		t.Fatalf("interrupt runtime=%+v", interrupted.Session)
	}
	time.Sleep(2 * time.Millisecond)
	_, _ = office.IngestEvent(map[string]any{"type": "session_prompt", "sessionId": "claude:runtime-check", "text": "continue after interrupt"})
	resumed := getRuntime()
	if resumed.Session == nil || resumed.Session.State != "working" || resumed.Session.LastPromptAt <= resumed.Session.LastInterruptedAt {
		t.Fatalf("new prompt runtime=%+v", resumed.Session)
	}
}

func ownerHiredPatch(t *testing.T, owner *hook.Client, pane string, expected int, at int64) error {
	t.Helper()
	status, _, err := owner.DoSigned(http.MethodPatch, "/state/hired/"+pane, []byte(`{"expectedAgentPid":`+itoa(expected)+`,"lastAnswerAt":`+itoa64(at)+`}`), time.Second)
	if err != nil {
		return err
	}
	if status != http.StatusNoContent {
		t.Fatalf("hired patch status=%d", status)
	}
	return nil
}

func itoa(v int) string          { return strconv.Itoa(v) }
func itoa64(v int64) string      { return strconv.FormatInt(v, 10) }
func ptrString(v string) *string { return &v }
