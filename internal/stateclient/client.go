package stateclient

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"time"

	"github.com/alexpalyan/agent-office/internal/config"
	"github.com/alexpalyan/agent-office/internal/hook"
	"github.com/alexpalyan/agent-office/internal/statedb"
	"github.com/alexpalyan/agent-office/internal/zentty"
)

const DefaultTimeout = 2 * time.Second

var ErrServerUnavailable = errors.New("server-unavailable: start the Agent Office server with `agent-office start`")

type APIError struct {
	Status int
	Reason string
}

func (e *APIError) Error() string {
	if e.Reason != "" {
		return e.Reason
	}
	return fmt.Sprintf("server returned HTTP %d", e.Status)
}

// Client wraps the hook HTTP/signing client for the state API.
type Client struct {
	hookClient *hook.Client
	Timeout    time.Duration
}

// New uses the configured server port and the same credentials as hook clients.
func New(homeDir string, timeout time.Duration) (*Client, error) {
	rt := config.LoadRuntime()
	if homeDir == "" {
		homeDir = rt.HomeDir
	}
	if timeout <= 0 {
		timeout = DefaultTimeout
	}
	return NewWithPort(homeDir, rt.Port, timeout)
}

func NewWithPort(homeDir string, port int, timeout time.Duration) (*Client, error) {
	if timeout <= 0 {
		timeout = DefaultTimeout
	}
	return &Client{hookClient: hook.NewClient(homeDir, port), Timeout: timeout}, nil
}

func (c *Client) do(method, route string, body []byte, out any) error {
	if c == nil || c.hookClient == nil {
		return ErrServerUnavailable
	}
	timeout := c.Timeout
	if timeout <= 0 {
		timeout = DefaultTimeout
	}
	status, raw, err := c.hookClient.DoSigned(method, route, body, timeout)
	if err != nil {
		return ErrServerUnavailable
	}
	if status < http.StatusOK || status >= http.StatusMultipleChoices {
		var response struct {
			Reason string `json:"reason"`
		}
		_ = json.Unmarshal(raw, &response)
		return &APIError{Status: status, Reason: response.Reason}
	}
	if out != nil {
		if err := json.Unmarshal(raw, out); err != nil {
			return err
		}
	}
	return nil
}

func (c *Client) PutPane(p statedb.Pane) error {
	body, err := json.Marshal(p)
	if err != nil {
		return err
	}
	return c.do(http.MethodPost, "/state/panes", body, nil)
}

func (c *Client) DeletePane(sessionID string) error {
	return c.do(http.MethodDelete, "/state/panes/"+url.PathEscape(sessionID), nil, nil)
}

func (c *Client) GetPane(sessionID string) (*statedb.Pane, error) {
	var pane statedb.Pane
	if err := c.do(http.MethodGet, "/state/panes/"+url.PathEscape(sessionID), nil, &pane); err != nil {
		return nil, err
	}
	return &pane, nil
}

func (c *Client) ListPanes(paneID, worklaneID string) ([]statedb.Pane, error) {
	query := url.Values{}
	if paneID != "" {
		query.Set("paneId", paneID)
	}
	if worklaneID != "" {
		query.Set("worklaneId", worklaneID)
	}
	route := "/state/panes"
	if encoded := query.Encode(); encoded != "" {
		route += "?" + encoded
	}
	var response struct {
		Panes []statedb.Pane `json:"panes"`
	}
	if err := c.do(http.MethodGet, route, nil, &response); err != nil {
		return nil, err
	}
	return response.Panes, nil
}

func PaneRecord(p statedb.Pane) zentty.PaneRecord {
	return zentty.PaneRecord{SessionID: p.SessionID, Tool: p.Tool, PaneID: p.PaneID, Token: p.Token, Socket: p.Socket, WorklaneID: p.WorklaneID, CLI: p.CLI, UpdatedAt: time.UnixMilli(p.UpdatedAt).UTC()}
}

func PaneState(p zentty.PaneRecord) statedb.Pane {
	return statedb.Pane{SessionID: p.SessionID, Tool: p.Tool, PaneID: p.PaneID, Token: p.Token, Socket: p.Socket, WorklaneID: p.WorklaneID, CLI: p.CLI, UpdatedAt: p.UpdatedAt.UnixMilli()}
}

func (c *Client) PaneSource() *zentty.PaneSource {
	return &zentty.PaneSource{
		Get: func(session string) (zentty.PaneRecord, bool, error) {
			p, err := c.GetPane(session)
			if err != nil {
				var apiErr *APIError
				if errors.As(err, &apiErr) && apiErr.Status == http.StatusNotFound {
					return zentty.PaneRecord{}, false, nil
				}
				return zentty.PaneRecord{}, false, err
			}
			return PaneRecord(*p), true, nil
		},
		List: func() ([]zentty.PaneRecord, error) {
			panes, err := c.ListPanes("", "")
			if err != nil {
				return nil, err
			}
			out := make([]zentty.PaneRecord, 0, len(panes))
			for _, p := range panes {
				out = append(out, PaneRecord(p))
			}
			return out, nil
		},
		Put:    func(p zentty.PaneRecord) error { return c.PutPane(PaneState(p)) },
		Delete: func(session string) error { return c.DeletePane(session) },
	}
}

func (c *Client) CreateLaunch(launch statedb.Launch) error {
	body, err := json.Marshal(launch)
	if err != nil {
		return err
	}
	return c.do(http.MethodPost, "/state/launches", body, nil)
}

func (c *Client) ClaimLaunch(id string) (*statedb.Launch, error) {
	var launch statedb.Launch
	if err := c.do(http.MethodPost, "/state/launches/"+url.PathEscape(id)+"/claim", nil, &launch); err != nil {
		return nil, err
	}
	return &launch, nil
}

func (c *Client) ReadyLaunch(id, paneID string) error {
	body, err := json.Marshal(map[string]string{"paneId": paneID})
	if err != nil {
		return err
	}
	return c.do(http.MethodPost, "/state/launches/"+url.PathEscape(id)+"/ready", body, nil)
}

func (c *Client) FailLaunch(id string) error {
	return c.do(http.MethodPost, "/state/launches/"+url.PathEscape(id)+"/failed", []byte(`{}`), nil)
}

func (c *Client) DeleteLaunch(id string) error {
	return c.do(http.MethodDelete, "/state/launches/"+url.PathEscape(id), nil, nil)
}

type LaunchStatus struct {
	State           string `json:"state"`
	ReadyPaneID     string `json:"readyPaneId"`
	ResumeSessionID string `json:"resumeSessionId"`
	ResumeLatest    bool   `json:"resumeLatest"`
}

func (c *Client) GetLaunchStatus(id string) (*LaunchStatus, error) {
	var status LaunchStatus
	if err := c.do(http.MethodGet, "/state/launches/"+url.PathEscape(id)+"/status", nil, &status); err != nil {
		return nil, err
	}
	return &status, nil
}

func (c *Client) PutHired(h statedb.Hired) error {
	body, err := json.Marshal(h)
	if err != nil {
		return err
	}
	return c.do(http.MethodPost, "/state/hired", body, nil)
}

func (c *Client) GetHired(paneID string) (*statedb.Hired, error) {
	var h statedb.Hired
	if err := c.do(http.MethodGet, "/state/hired/"+url.PathEscape(paneID), nil, &h); err != nil {
		return nil, err
	}
	return &h, nil
}

// HiredRuntime combines the private hired record with the office's current
// view of its session. Session is nil when the office does not track it.
type HiredRuntime struct {
	Hired   statedb.Hired        `json:"hired"`
	Session *SessionRuntimeState `json:"session,omitempty"`
}

type SessionRuntimeState struct {
	State             string `json:"state"`
	LastStatus        string `json:"lastStatus,omitempty"`
	LastPromptAt      int64  `json:"lastPromptAt,omitempty"`
	LastInterruptedAt int64  `json:"lastInterruptedAt,omitempty"`
}

func (c *Client) GetHiredRuntime(paneID string) (*HiredRuntime, error) {
	var runtime HiredRuntime
	if err := c.do(http.MethodGet, "/state/hired/"+url.PathEscape(paneID)+"/runtime", nil, &runtime); err != nil {
		return nil, err
	}
	return &runtime, nil
}

type RehireState struct {
	Hired  statedb.Hired  `json:"hired"`
	Launch statedb.Launch `json:"launch"`
}

func (c *Client) GetHiredForRehire(paneID string) (*RehireState, error) {
	var value RehireState
	if err := c.do(http.MethodGet, "/state/hired/"+url.PathEscape(paneID)+"/rehire", nil, &value); err != nil {
		return nil, err
	}
	return &value, nil
}

func (c *Client) ListHired(worklaneID string) ([]statedb.Hired, error) {
	route := "/state/hired"
	if worklaneID != "" {
		route += "?" + url.Values{"worklaneId": []string{worklaneID}}.Encode()
	}
	var response struct {
		Hired []statedb.Hired `json:"hired"`
	}
	if err := c.do(http.MethodGet, route, nil, &response); err != nil {
		return nil, err
	}
	return response.Hired, nil
}

func (c *Client) PatchHired(paneID string, expectedAgentPID int, patch statedb.HiredPatch) error {
	body, err := json.Marshal(struct {
		ExpectedAgentPID  int     `json:"expectedAgentPid"`
		TranscriptPath    *string `json:"transcriptPath,omitempty"`
		LastAnswerAt      *int64  `json:"lastAnswerAt,omitempty"`
		DismissingAt      *int64  `json:"dismissingAt,omitempty"`
		ClearLastAnswerAt bool    `json:"clearLastAnswerAt,omitempty"`
		ClearDismissingAt bool    `json:"clearDismissingAt,omitempty"`
	}{expectedAgentPID, patch.TranscriptPath, patch.LastAnswerAt, patch.DismissingAt, patch.ClearLastAnswerAt, patch.ClearDismissingAt})
	if err != nil {
		return err
	}
	return c.do(http.MethodPatch, "/state/hired/"+url.PathEscape(paneID), body, nil)
}

func (c *Client) DeleteHired(paneID string) error {
	return c.do(http.MethodDelete, "/state/hired/"+url.PathEscape(paneID), nil, nil)
}
