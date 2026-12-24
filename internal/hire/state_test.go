package hire

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/alexpalyan/agent-office/internal/auth"
	"github.com/alexpalyan/agent-office/internal/statedb"
)

var hireTestServers sync.Map

const hireTestKey = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

func hireTestDB(home string) *statedb.DB {
	value, ok := hireTestServers.Load(home)
	if !ok {
		return nil
	}
	return value.(struct {
		server *httptest.Server
		db     *statedb.DB
	}).db
}

func setupHireTestState(t *testing.T, home string) {
	t.Helper()
	if _, ok := hireTestServers.Load(home); ok {
		return
	}
	db, err := statedb.Open(home)
	if err != nil {
		t.Fatal(err)
	}
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		origin := "test"
		if r.URL.Path == "/state/launches" && r.Method == http.MethodPost {
			var l statedb.Launch
			_ = json.NewDecoder(r.Body).Decode(&l)
			l.Origin = origin
			if e := db.PutLaunch(l); e != nil {
				writeTestStateErr(w, e)
			} else {
				w.WriteHeader(204)
			}
			return
		}
		if strings.HasPrefix(r.URL.Path, "/state/launches/") {
			parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
			if len(parts) == 4 && parts[3] == "claim" {
				launch, e := db.ClaimLaunch(origin, parts[2], time.Now(), 2*time.Minute)
				if e != nil {
					writeTestStateErr(w, e)
				} else {
					writeTestStateJSON(w, launch)
				}
				return
			}
			if len(parts) == 4 && parts[3] == "ready" {
				var b struct {
					PaneID string `json:"paneId"`
				}
				_ = json.NewDecoder(r.Body).Decode(&b)
				_, e := db.TransitionLaunchForOrigin(origin, parts[2], "ready", b.PaneID)
				if e != nil {
					writeTestStateErr(w, e)
				} else {
					w.WriteHeader(204)
				}
				return
			}
			if len(parts) == 4 && parts[3] == "failed" {
				_, e := db.TransitionLaunchForOrigin(origin, parts[2], "failed", "")
				if e != nil {
					writeTestStateErr(w, e)
				} else {
					w.WriteHeader(204)
				}
				return
			}
			if len(parts) == 4 && parts[3] == "status" {
				l, e := db.GetLaunchForOrigin(origin, parts[2])
				if e != nil {
					writeTestStateErr(w, e)
				} else {
					writeTestStateJSON(w, map[string]any{"state": l.State, "readyPaneId": l.ReadyPaneID, "resumeSessionId": l.ResumeSessionID, "resumeLatest": l.ResumeLatest})
				}
				return
			}
			if len(parts) == 3 && r.Method == http.MethodDelete {
				deleted, e := db.DeleteLaunchForOrigin(origin, parts[2])
				if e != nil || !deleted {
					w.WriteHeader(404)
				} else {
					w.WriteHeader(204)
				}
				return
			}
		}
		if r.URL.Path == "/state/panes" && r.Method == http.MethodPost {
			var p statedb.Pane
			_ = json.NewDecoder(r.Body).Decode(&p)
			p.Origin = origin
			if _, e := db.PutPaneWithResumeStatus(p); e != nil {
				writeTestStateErr(w, e)
			} else {
				w.WriteHeader(http.StatusNoContent)
			}
			return
		}
		if r.URL.Path == "/state/hired" && r.Method == http.MethodPost {
			var h statedb.Hired
			_ = json.NewDecoder(r.Body).Decode(&h)
			h.Origin = origin
			if e := db.PutHired(h); e != nil {
				writeTestStateErr(w, e)
			} else {
				w.WriteHeader(204)
			}
			return
		}
		if r.URL.Path == "/state/hired" && r.Method == http.MethodGet {
			rows, e := db.ListHired(origin, r.URL.Query().Get("worklaneId"))
			if e != nil {
				writeTestStateErr(w, e)
			} else {
				writeTestStateJSON(w, map[string]any{"hired": rows})
			}
			return
		}
		if strings.HasPrefix(r.URL.Path, "/state/hired/") {
			path := strings.TrimPrefix(r.URL.Path, "/state/hired/")
			if r.Method == http.MethodGet && strings.HasSuffix(path, "/rehire") {
				pane, _ := url.PathUnescape(strings.TrimSuffix(path, "/rehire"))
				hired, e := db.GetRetainedHiredForOrigin(origin, pane)
				if e != nil {
					writeTestStateErr(w, e)
					return
				}
				launch, e := db.GetLaunchForOrigin(origin, hired.LaunchID)
				if e != nil {
					writeTestStateErr(w, e)
					return
				}
				launch.Task = ""
				writeTestStateJSON(w, map[string]any{"hired": hired, "launch": launch})
				return
			}
			pane, _ := url.PathUnescape(path)
			switch r.Method {
			case http.MethodGet:
				h, e := db.GetHiredForOrigin(origin, pane)
				if e != nil {
					writeTestStateErr(w, e)
				} else {
					writeTestStateJSON(w, h)
				}
			case http.MethodDelete:
				ok, e := db.DeleteHiredForOrigin(origin, pane)
				if e != nil || !ok {
					w.WriteHeader(404)
				} else {
					w.WriteHeader(204)
				}
			case http.MethodPatch:
				var b struct {
					Expected     int     `json:"expectedAgentPid"`
					Transcript   *string `json:"transcriptPath"`
					Answer       *int64  `json:"lastAnswerAt"`
					Dismissing   *int64  `json:"dismissingAt"`
					ClearLast    bool    `json:"clearLastAnswerAt"`
					ClearDismiss bool    `json:"clearDismissingAt"`
				}
				_ = json.NewDecoder(r.Body).Decode(&b)
				if e := db.UpdateHiredForOrigin(origin, pane, b.Expected, statedb.HiredPatch{TranscriptPath: b.Transcript, LastAnswerAt: b.Answer, DismissingAt: b.Dismissing, ClearLastAnswerAt: b.ClearLast, ClearDismissingAt: b.ClearDismiss}); e != nil {
					writeTestStateErr(w, e)
				} else {
					w.WriteHeader(204)
				}
			}
			return
		}
		w.WriteHeader(404)
	})
	ts := httptest.NewServer(handler)
	if err := auth.WriteClientConfig(home, auth.ClientConfig{Name: "test", URL: ts.URL, Key: hireTestKey}); err != nil {
		ts.Close()
		_ = db.Close()
		t.Fatal(err)
	}
	hireTestServers.Store(home, struct {
		server *httptest.Server
		db     *statedb.DB
	}{ts, db})
	t.Cleanup(func() {
		if v, ok := hireTestServers.LoadAndDelete(home); ok {
			x := v.(struct {
				server *httptest.Server
				db     *statedb.DB
			})
			x.server.Close()
			_ = x.db.Close()
		}
	})
}

func writeTestStateJSON(w http.ResponseWriter, value any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(value)
}
func writeTestStateErr(w http.ResponseWriter, err error) {
	status := 409
	reason := "state-conflict"
	if err == statedb.ErrNotFound {
		status = 404
		reason = "not-found"
	}
	w.WriteHeader(status)
	writeTestStateJSON(w, map[string]string{"reason": reason})
}

func writeHiredPaneForTest(t *testing.T, home, pane string, record hiredPaneRecord) error {
	t.Helper()
	setupHireTestState(t, home)
	if err := putHiredRecord(home, pane, record); err != nil {
		return err
	}
	if err := ensurePrivateDir(hiredRecordsDir(home)); err != nil {
		return err
	}
	data, err := json.Marshal(record)
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(hiredRecordsDir(home), pane+".json"), data, 0o600)
}

func hiredRecordsDir(home string) string { return filepath.Join(home, "hired") }

func readHiredPaneForTest(t *testing.T, home, pane string) hiredPaneRecord {
	t.Helper()
	client, err := hiredStateClient(home)
	if err != nil {
		t.Fatal(err)
	}
	stored, err := client.GetHired(pane)
	if err != nil {
		t.Fatal(err)
	}
	return hiredFromState(stored)
}

func writePaneLaunchForTest(t *testing.T, home, id string, launch launchFile, worklane string) error {
	t.Helper()
	setupHireTestState(t, home)
	c, err := hiredStateClient(home)
	if err != nil {
		return err
	}
	return c.CreateLaunch(launchToState(id, launch, worklane))
}
